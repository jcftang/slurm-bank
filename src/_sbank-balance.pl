#!/usr/bin/perl -w

# Emulate Gold's 'mybalance' script for SLURM
#
# Assumes Enforced Limits, with GrpCPUMins set on Accounts (not users)
#
# Specifically, the following must be set in slurm.conf:
#     AccountingStorageEnforce=limits or AccountingStorageEnforce=safe
#
# Note there is no longer a requirement to disable half-life decay, as in
# previous versions.
#
# Requires 'sacctmgr' and 'sreport', and requires a SlurmDBD.
#
# The default reports scrape the usage data from local *_usage files (via
# sshare); these will report the usage (which may have been Decayed or
# Reset) and the available Balance (if there is a Limit set on the account).
#
# The tool can also give a report of historical usage from the SlurmDBD (via
# sreport); no limits or balance are reported in this case, just usage.
#

# TODO:
# - re-write using SLURM-Perl API


use strict;
use warnings;
use Getopt::Std;
use POSIX qw(strftime);


my %acc_limits = ();
my %acc_usage = ();
my %user_usage_per_acc = ();
my @my_accs = ();
my $thisuser = (getpwuid($<))[0];	# who is running the script
my $showallusers = 1;
my $showallaccs = 0;
my $show_unformatted_balance = 0;
my $clustername = "";
my $accountname = "";
my $sreport_start = "";
my $sreport_end   = "";
my $SREPORT_END_OFFSET = 172800;	# 2 days to avoid DST issues, in seconds


#####################################################################
# subroutines
#####################################################################
sub usage {
	print "Usage:\n";
	print "$0 [-h] [-c clustername] [-b accountname] [-a accountname] [-A] [-u username] [-U] [-s yyyy-mm-dd]\n";
	print "\t-h:\tshow this help message\n";
	print "\t-c:\treport on cluster 'clustername' (defaults to the local cluster)\n";
	print "\t-b:\treport unformatted balance of account 'accountname'\n";
	print "\t-a:\treport balance of account 'accountname' (defaults to all accounts of the current user)\n";
	print "\t-A:\treport all accounts (defaults to all accounts of the current user)\n";
	print "\t-U:\treport only the current user's balances (defaults to all users in all accounts of the current user)\n";
	print "\t-u:\treport information for the given username, instead of the current user\n";
	die   "\t-s:\treport historical user/account usage from the DBD via 'sreport', starting from yyyy-mm-dd\n";
}

# validate a Slurm identifier (cluster, account, or username)
sub validate_identifier {
	my ($label, $value) = @_;

	if (!defined($value) || $value !~ /^[A-Za-z0-9_][A-Za-z0-9_.@-]*$/) {
		die "$0: invalid $label: '" . (defined($value) ? $value : "") . "'\n";
	}

	return $value;
}

# validate a comma-separated list of Slurm account names
sub validate_account_list {
	my ($value) = @_;

	if (!defined($value) || $value !~ /^[A-Za-z0-9_][A-Za-z0-9_.@-]*(?:,[A-Za-z0-9_][A-Za-z0-9_.@-]*)*$/) {
		die "$0: invalid account list: '" . (defined($value) ? $value : "") . "'\n";
	}

	return $value;
}

# close a child pipe and verify the child exited cleanly
sub close_pipe {
	my ($fh, $cmd) = @_;

	if (!close($fh)) {
		if ($!) {
			die "$0: error closing $cmd pipe: $!\n";
		}
		my $rc  = $? >> 8;
		my $sig = $? & 127;
		if ($sig) {
			die "$0: $cmd terminated by signal $sig\n";
		}
		die "$0: $cmd exited with status $rc\n";
	}
}

# format minutes as hours, with thousands comma separator
sub fmt_mins_as_hrs {
	my $n = shift;

	if ($n == 0) { return 0; } # nothing to do for 0 hours

	return thous(sprintf("%.0f", $n/60));
}

# add commas
sub thous {
	my $n = shift;
	1 while ($n =~ s/^(-?\d+)(\d{3})/$1,$2/);
	return $n;
}

# print headers for the output
sub print_headers {
	my $use_sreport = shift;

	if ($use_sreport) {
		printf "%s\n", "-"x70;
		printf "User/Account Utilisation on %s %s - %s\n",
			$clustername, $sreport_start, $sreport_end;
		print "Time reported in CPU Hours\n";
		printf "%s\n", "-"x70;
		printf "%-10s %9s | %14s %9s\n",
			"User", "Usage", "Account", "Usage";
		printf "%10s %9s + %14s %9s\n",
			"-"x10, "-"x9, "-"x14, "-"x9;
	} else {
		printf "%-10s %9s | %14s %9s | %13s %9s (CPU hrs)\n",
			"User", "Usage", "Account", "Usage", "Account Limit", "Available";
		printf "%10s %9s + %14s %9s + %13s %9s\n",
			"-"x10, "-"x9, "-"x14, "-"x9, "-"x13, "-"x9;
	}
}

# print the formatted values
sub print_values {
	my ($user_label, $user_usage, $acc, $acc_usage_mins, $acc_limit, $use_sreport) = @_;

	if ($use_sreport) {
		printf "%-10s %9s | %14s %9s\n",
			$user_label, fmt_mins_as_hrs($user_usage),
			$acc, fmt_mins_as_hrs($acc_usage_mins);
	} else {
		printf "%-10s %9s | %14s %9s | %13s %9s\n",
			$user_label, fmt_mins_as_hrs($user_usage),
			$acc, fmt_mins_as_hrs($acc_usage_mins),
			fmt_mins_as_hrs($acc_limit),
			($acc_limit == 0) ? "N/A" : fmt_mins_as_hrs($acc_limit - $acc_usage_mins);
	}
}

# print the formatted values
sub print_results {
	my ($multiple_users, $multiple_accs, $include_root, $use_sreport) = @_;

	my @account_list = sort keys %user_usage_per_acc;
	my $first_iter   = 1;

	if ($include_root) {
		# instead of a purely sorted list, show the 'ROOT' account first (assuming
		# that the account is actually called 'ROOT')
		my $root_acc = 'ROOT';

		# linear search (even though the list is sorted and we could do a binary)
		my $index = 0;
		$index++ until ($index > $#account_list || $account_list[$index] eq $root_acc);

		if ($index <= $#account_list) {
			# remove that index from the array
			splice(@account_list, $index, 1);

			# and push 'ROOT' back as the first element
			unshift(@account_list, $root_acc);
		}
	}

	print_headers($use_sreport);

	# now print the values, including those users with no usage
	foreach my $account (@account_list) {

		if (!$first_iter && $multiple_accs) {
			# separate each account
			print "\n";
		}
		$first_iter = 0;

		# stop warnings if this account doesn't have any usage or limit
		my $acc_u = exists($acc_usage{$account}) ? $acc_usage{$account} : 0;
		my $acc_l = exists($acc_limits{$account}) ? $acc_limits{$account} : 0;

		if (!$multiple_users) {
			# only reporting for a single user
			my $user_u = defined($user_usage_per_acc{$account}{$thisuser})
				? $user_usage_per_acc{$account}{$thisuser}
				: 0;
			print_values($thisuser, $user_u, $account, $acc_u, $acc_l, $use_sreport);

		} else {
			# else loop over the users
			foreach my $user (sort keys %{ $user_usage_per_acc{$account} }) {
				# then each subsequent line is an individual user
				# (already in alphabetical order)

				my $rawusage = defined($user_usage_per_acc{$account}{$user})
					? $user_usage_per_acc{$account}{$user}
					: 0;

				# highlight current user
				my $display_user = (defined($thisuser) && $user eq $thisuser)
					? "$user *"
					: $user;

				print_values($display_user, sprintf("%.0f", $rawusage), $account, $acc_u, $acc_l, $use_sreport);
			}
		}
	}
}

# query sacctmgr to find the list of users and accounts
# populates the global %user_usage_per_acc HashOfHash
# if $populate_my_accs is true, also populate global @my_accs list
sub query_users_and_accounts {
	my ($account_param, $user_param, $populate_my_accs) = @_;

	my @cmd = (
		'sacctmgr', 'list', 'accounts', 'withassoc', '-np',
		"clusters=$clustername",
		'format=Account,User',
	);

	if ($account_param) {
		validate_identifier('account', $account_param);
		push @cmd, "accounts=$account_param";
	}
	if ($user_param) {
		validate_identifier('username', $user_param);
		push @cmd, "users=$user_param";
	}

	# open the pipe and run the query
	open(my $sacctmgr, '-|', @cmd)
		or die "$0: Unable to run sacctmgr: $!\n";

	while (<$sacctmgr>) {
		# only show outputs for accounts with user associations
		if (/^\s*([^|]+)\|([^|]+)\|/) {
			my $account = uc($1); # normalise account names to uppercase
			my $user    = $2;

			next if $account_param && $account ne uc($account_param);
			next if $user_param && $user ne $user_param;

			# put in a zero usage explicitly if the user hasn't run at all
			$user_usage_per_acc{$account}{$user} = 0;
		}
	}

	close_pipe($sacctmgr, 'sacctmgr');

	if ($populate_my_accs) {
		# but only look at my accounts, not all accounts
		foreach my $account (sort keys %user_usage_per_acc) {
			if (defined($thisuser) && exists($user_usage_per_acc{$account}{$thisuser})) {
				push @my_accs, $account;
			} else {
				# remove the account
				delete $user_usage_per_acc{$account};
			}
		}
	}
}

# query sreport to find the actual usage, for users and/or accounts
# populates the global %user_usage_per_acc HashOfHash
sub query_sreport_user_and_account_usage {
	my ($account_param, $thisuser_only) = @_;

	if ($account_param eq "") {
		die "$0: Unable to run sreport as the account list is empty (the user/account doesn't exist on the cluster perhaps)\n";
	}

	validate_account_list($account_param);
	my %requested_accs = map { uc($_) => 1 } split(/,/, $account_param);

	my @cmd = (
		'sreport', '-t', 'minutes', '-np', 'cluster', 'AccountUtilizationByUser',
		"start=$sreport_start",
		"end=$sreport_end",
		"clusters=$clustername",
		"account=$account_param",
	);

	# open the pipe and run the query
	open(my $sreport, '-|', @cmd)
		or die "$0: Unable to run sreport: $!\n";

	while (<$sreport>) {
		chomp;
		# only show outputs for accounts we're part of
		if (/^\s*[^|]+\|([^|]*)\|([^|]*)\|[^|]*\|([^|]*)/) {
			my $account = uc($1); # normalise account names to uppercase
			my $user    = $2;
			my $raw_str = $3;
			my $rawusage = ($raw_str =~ /^\d+(?:\.\d+)?$/) ? $raw_str : 0;

			next unless exists($requested_accs{$account}) && exists($acc_limits{$account});

			if ($user eq "") {
				# the first line is the overall account usage
				$acc_usage{$account} = $rawusage;
			} elsif ($thisuser_only) {
				if (defined($thisuser) && $user eq $thisuser) {
					# only reporting on the given user, not on all users in the account
					$user_usage_per_acc{$account}{$thisuser} = $rawusage;
				}
			} else {
				# otherwise report on all users in the account
				$user_usage_per_acc{$account}{$user} = $rawusage;
			}
		}
	}

	close_pipe($sreport, 'sreport');
}

# query sshare to find the actual usage, for users and/or accounts
# populates the global %user_usage_per_acc HashOfHash
sub query_sshare_user_and_account_usage {
	my ($account_param, $balance_only, $thisuser_only) = @_;

	if ($account_param eq "") {
		die "$0: Unable to run sshare as the account list is empty (the user/account doesn't exist on the cluster perhaps)\n";
	}

	validate_account_list($account_param);
	my %requested_accs = map { uc($_) => 1 } split(/,/, $account_param);

	my @cmd = ('sshare', '-hp', '-M', $clustername);
	if ($thisuser_only) {
		validate_identifier('username', $thisuser);
		push @cmd, '-u', $thisuser;
	} else {
		push @cmd, '-a';
	}
	push @cmd, '-A', $account_param;

	# open the pipe and run the query
	open(my $sshare, '-|', @cmd)
		or die "$0: Unable to run sshare: $!\n";

	while (<$sshare>) {
		chomp;
		# only show outputs for accounts we're part of
		if (/^\s*([^|]+)\|([^|]*)\|[^|]*\|[^|]*\|([^|]*)/) {
			my $account = uc($1); # normalise account names to uppercase
			my $user    = $2;
			my $raw_str = $3;
			my $rawusage = ($raw_str =~ /^\d+(?:\.\d+)?$/) ? $raw_str : 0;

			next unless exists($requested_accs{$account}) && exists($acc_limits{$account});

			if ($user eq "") {
				# the first line is the overall account usage
				$acc_usage{$account} = sprintf("%.0f", $rawusage/60); # sshare reports in seconds
			} elsif (!$balance_only) {
				if ($thisuser_only) {
					if (defined($thisuser) && $user eq $thisuser) {
						# only reporting on the given user, not on all users in the account
						$user_usage_per_acc{$account}{$thisuser} = sprintf("%.0f", $rawusage/60); # sshare reports in seconds
					}
				} else {
					# otherwise report on all users in the account
					$user_usage_per_acc{$account}{$user} = sprintf("%.0f", $rawusage/60); # sshare reports in seconds
				}
			}
		}
	}

	close_pipe($sshare, 'sshare');
}


#####################################################################
# get options
#####################################################################
my %opts;
getopts('hc:b:a:Au:Us:', \%opts) || usage();

if (defined($opts{h})) {
	usage();
}

if (defined($opts{c})) {
	$clustername = validate_identifier('cluster name', $opts{c});
}

if (defined($opts{b})) {
	$show_unformatted_balance = 1;
	$showallusers = 0;
	$accountname = uc(validate_identifier('account name', $opts{b}));
}

if (defined($opts{a})) {
	if ($show_unformatted_balance) {
		die "$0: the '-b' and '-a' options cannot be combined. Exiting..\n";
	}
	$accountname = uc(validate_identifier('account name', $opts{a}));
}

if (defined($opts{A})) {
	if ($show_unformatted_balance) {
		die "$0: the '-b' and '-A' options cannot be combined. Exiting..\n";
	}
	$showallaccs = 1;
}

if (defined($opts{u})) {
	$thisuser = validate_identifier('username', $opts{u});
} elsif (defined($thisuser)) {
	validate_identifier('username', $thisuser);
}

if (defined($opts{U})) {
	$showallusers = 0;
}

if (!$showallusers && $showallaccs) {
	die "$0: the '-U' and '-A' options cannot be combined. Exiting..\n";
}

if (defined($opts{s})) {
	unless ($opts{s} =~ /^\d{4}-\d{2}-\d{2}$/) { usage(); }

	if (defined($opts{b})) {
		die "$0: the 'sreport' parameter doesn't make sense for the unformatted balance query. Exiting..\n";
	}

	$sreport_start = $opts{s};
	$sreport_end   = strftime "%Y-%m-%d", (localtime(time() + $SREPORT_END_OFFSET));
}


#####################################################################
# start
# get the local clustername, or use the given clustername
#####################################################################

if ($clustername eq "") {
	open(my $scontrol, '-|', 'scontrol', 'show', 'config')
		or die "$0: Unable to run scontrol: $!\n";

	while (<$scontrol>) {
		if (/^ClusterName\s*=\s*(\S+)/) {
			$clustername = $1;
		}
	}

	close_pipe($scontrol, 'scontrol');

	if ($clustername eq "") {
		die "$0: Unable to determine local cluster name via scontrol. Exiting..\n";
	}
	validate_identifier('cluster name', $clustername);
}


#####################################################################
# run sacctmgr to find all Account limits from the list of
# Associations
# note that gives us the current active Accounts, which is useful
# because sreport will show usage from deleted accounts
#####################################################################

open(my $sacctmgr, '-|',
	'sacctmgr', 'list', 'association',
	"cluster=$clustername",
	'format=Account,User,GrpCPUMins',
	'-p', '-n',
) or die "$0: Unable to run sacctmgr: $!\n";

# GrpCPUMins are not in 'sreport'
while (<$sacctmgr>) {
	chomp;
	# format is "acct_string|user_string|nnnn|" where nnnn is the number of GrpCPUMins allocated
	# only account-level associations (empty user_string) define account limits
	if (/^([^|]+)\|([^|]*)\|([^|]*)/) {
		my $acct  = uc($1); # normalise account names to uppercase
		my $usr   = $2;
		my $limit = $3;

		next if $usr ne "";

		if ($limit =~ /^\d+(?:\.\d+)?$/) {
			$acc_limits{$acct} = sprintf("%.0f", $limit);
		} elsif (!exists($acc_limits{$acct})) {
			# store all accounts, even those without GrpCPUMins allocated, so we can report usage
			$acc_limits{$acct} = 0;
		}
	}
}

close_pipe($sacctmgr, 'sacctmgr');


#########################################################################################
# main code: there are a few different combinations:
# - Scenario #1 show unformatted balance as a single figure, for the named account (-b)
# - Scenario #2 showallusers in a named account (-a)
# - Scenario #3 show only my usage in a named account (-U -a)
# - Scenario #4 showallusers in every account, not just mine (-A)
# - Scenario #5 showallusers in all of my accounts (default)
# - Scenario #6 show only my usage, in all of my accounts (-U)
#########################################################################################


if ($show_unformatted_balance && $accountname ne "") {
	#####################################################################
	# - Scenario #1 show unformatted balance as a single figure, for the named account
	# show only the balance for $accountname, unformatted
	#####################################################################

	if (!exists($acc_limits{$accountname})) {
		die "$0: account '$accountname' doesn't exist. Exiting..\n";
	}

	# SSHARE: get the usage value, for the single given account
	query_sshare_user_and_account_usage($accountname, 1, 0);

	if (!defined($acc_usage{$accountname}) || $acc_usage{$accountname} eq "") {
		die "$0: invalid account string '$accountname'\n";
	}

	if ($acc_limits{$accountname} == 0) {
		print "N/A\n";
	} else {
		# this is minutes - we need to convert to hours
		printf "%.0f\n", (($acc_limits{$accountname} - $acc_usage{$accountname})/60);
	}

} elsif ($showallusers && $accountname ne "") {
	#####################################################################
	# - Scenario #2 showallusers in a named account
	# only look to a specified account, rather than all
	# show all users in the given account
	#####################################################################

	if (!exists($acc_limits{$accountname})) {
		die "$0: account '$accountname' doesn't exist. Exiting..\n";
	}

	# first obtain the full list of users for this account; sreport won't report
	# on them if they have no usage
	query_users_and_accounts($accountname, "", 0);

	if (defined($opts{s})) {
		# SREPORT: get the usage values (for all users in the account), for just the named account
		query_sreport_user_and_account_usage($accountname, 0);
	} else {
		# SSHARE: get the usage values (for all users in the account), for just the named account
		query_sshare_user_and_account_usage($accountname, 0, 0);
	}

	# display formatted output
	print_results(1, 0, 0, defined($opts{s}));

} elsif (!$showallusers && $accountname ne "") {
	#####################################################################
	# - Scenario #3 show only my usage in a named account (-U -a)
	#####################################################################

	if (!exists($acc_limits{$accountname})) {
		die "$0: account '$accountname' doesn't exist. Exiting..\n";
	}

	query_users_and_accounts($accountname, $thisuser, 1);

	if (!@my_accs) {
		die "$0: user '$thisuser' has no association with account '$accountname'. Exiting..\n";
	}

	if (defined($opts{s})) {
		# SREPORT: get the usage values (for just the given user), for the named account
		query_sreport_user_and_account_usage($accountname, 1);
	} else {
		# SSHARE: get the usage values (for just the given user), for the named account
		query_sshare_user_and_account_usage($accountname, 0, 1);
	}

	# display formatted output
	print_results(0, 0, 0, defined($opts{s}));

} elsif ($showallusers && $showallaccs) {
	#####################################################################
	# - Scenario #4 showallusers in every account, not just mine
	# we need to show all users in ALL Accounts
	#####################################################################

	# first obtain the full list of users for all accounts; sreport won't report
	# on them if they have no usage
	query_users_and_accounts("", "", 0);

	if (defined($opts{s})) {
		# SREPORT: get the usage values (for all users in the accounts), for all accounts (all the ones found by sacctmgr above)
		query_sreport_user_and_account_usage(join(',', sort(keys (%acc_limits))), 0);
	} else {
		# SSHARE: get the usage values (for all users in the accounts), for all accounts (all the ones found by sacctmgr above)
		query_sshare_user_and_account_usage(join(',', sort(keys (%acc_limits))), 0, 0);
	}

	# display formatted output
	print_results(1, 1, 1, defined($opts{s}));

} elsif ($showallusers) {
	#####################################################################
	# - Scenario #5 showallusers in all of my accounts
	# if we need to show all users in all our Accounts, then we have to
	# run sacctmgr first, then sreport - first to find all Accounts that I'm a part of,
	# and secondly to dump all users in those accounts
	#####################################################################

	# first obtain the full list of users for all accounts; sreport won't report
	# on them if they have no usage
	query_users_and_accounts("", "", 1);

	if (defined($opts{s})) {
		# SREPORT: get the usage values (for all users in the accounts), for all the accounts of the given user
		query_sreport_user_and_account_usage(join(',', sort(@my_accs)), 0);
	} else {
		# SSHARE: get the usage values (for all users in the accounts), for all the accounts of the given user
		query_sshare_user_and_account_usage(join(',', sort(@my_accs)), 0, 0);
	}

	# display formatted output
	print_results(1, 1, 0, defined($opts{s}));

} else {
	#####################################################################
	# - Scenario #6 show only my usage, in all of my accounts
	# only show my usage in the Accounts
	# run sacctmgr first, then sreport - first to find all Accounts that I'm a part of,
	# and secondly to dump all users in those accounts
	#####################################################################

	query_users_and_accounts("", $thisuser, 1);

	if (defined($opts{s})) {
		# SREPORT: get the usage values (for just the given user), for all the accounts of the given user
		query_sreport_user_and_account_usage(join(',', sort(@my_accs)), 1);
	} else {
		# SSHARE: get the usage values (for just the given user), for all the accounts of the given user
		query_sshare_user_and_account_usage(join(',', sort(@my_accs)), 0, 1);
	}

	# display formatted output
	print_results(0, 0, 0, defined($opts{s}));

}

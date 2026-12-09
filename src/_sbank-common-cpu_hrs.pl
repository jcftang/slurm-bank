#!/usr/bin/perl -w

# Display available CPU hours/minutes/seconds per
# interval (year/month/week/day) on a given cluster
#
# Default to CPU hours/mins/secs per year on all clusters
#
# Obtain and format the data from SLURM's sinfo


use strict;
use warnings;
use Getopt::Std;

my ($clustername, $partition, $interval, $display_period);

sub usage {
	print "Usage:\n";
	die "$0 [-t {all|hours|minutes|seconds}] [-i {year|month|week|day}] [-p <partition>] [-M all|<clustername>]\n";
}

# validate a Slurm identifier list (comma-separated cluster or partition names)
sub validate_slurm_list {
	my ($label, $value) = @_;

	if (!defined($value) || $value !~ /^[A-Za-z0-9_][A-Za-z0-9_.@-]*(?:,[A-Za-z0-9_][A-Za-z0-9_.@-]*)*$/) {
		die "$0: invalid $label: '" . (defined($value) ? $value : "") . "'\n";
	}

	return $value;
}

# add commas
sub thous {
	my $n = shift;
	1 while ($n =~ s/^(-?\d+)(\d{3})/$1,$2/);
	return $n;
}


# get options
my %opts;
getopts('ht:p:i:M:', \%opts) || usage();

if (defined($opts{h})) {
	usage();
}

if (defined($opts{t})) {
	$display_period = $opts{t};
} else {
	$display_period = "all";
}

if (defined($opts{i})) {
	$interval = $opts{i};
} else {
	$interval = "year";
}

if (defined($opts{M})) {
	$clustername = ($opts{M} ne "")
		? validate_slurm_list('cluster name', $opts{M})
		: "";
} else {
	$clustername = "all";
}

if (defined($opts{p})) {
	$partition = validate_slurm_list('partition', $opts{p});
} else {
	$partition = "";
}

my %interval_secs = (
	year  => 60 * 60 * 24 * 365,
	month => 60 * 60 * 24 * 30,
	week  => 60 * 60 * 24 * 7,
	day   => 60 * 60 * 24,
);

if (!exists($interval_secs{$interval})) {
	usage();
}

my %valid_periods = map { $_ => 1 } qw(hours minutes seconds all);
if (!exists($valid_periods{$display_period})) {
	usage();
}


# run sinfo
my @sinfo_cmd = ('sinfo', '-o', '%C', '-h');
if ($clustername ne "") {
	push @sinfo_cmd, '-M', $clustername;
}
if ($partition ne "") {
	push @sinfo_cmd, '-p', $partition;
}

open(my $sinfo, '-|', @sinfo_cmd) or die "$0: Unable to run sinfo: $!\n";

# grab the data
while (<$sinfo>) {
	chomp;
	if (/^CLUSTER:\s*(\S+)/) {
		$clustername = $1;
		next;
	}
	next if /^CPUS/;
	next if /^\s*$/;

	my $n_cores;
	if (m#^\d+/\d+/\d+/(\d+)#) {
		$n_cores = $1;
	}

	# sinfo not successful?
	if (!defined($n_cores) || $n_cores <= 0) {
		die "$0: Unable to read the number of cores\n";
	}

	# calc the number of seconds
	my $cpu_secs = $n_cores * $interval_secs{$interval};

	# format the output
	my $result;
	if ($display_period eq "hours") {
		$result = sprintf("%16s", thous($cpu_secs / 3600) . " hrs");
	} elsif ($display_period eq "minutes") {
		$result = sprintf("%20s", thous($cpu_secs / 60) . " mins");
	} elsif ($display_period eq "seconds") {
		$result = sprintf("%22s", thous($cpu_secs) . " secs");
	} elsif ($display_period eq "all") {
		$result = sprintf("%16s", thous($cpu_secs / 3600) . " hrs")
			. sprintf("%20s", thous($cpu_secs / 60) . " mins")
			. sprintf("%22s", thous($cpu_secs) . " secs");
	}

	# output
	printf "Cluster = %-10s", (($clustername eq "") ? "<local>" : $clustername);
	if ($partition ne "") {
		printf "Partition = %-9s", $partition;
	}
	printf "Cores = %6d  ", $n_cores;
	printf "Period = %-7s", $interval;
	printf "Avail = %s\n", $result;
}

# tidy up
if (!close($sinfo)) {
	if ($!) {
		die "$0: error closing sinfo pipe: $!\n";
	}
	my $rc  = $? >> 8;
	my $sig = $? & 127;
	if ($sig) {
		die "$0: sinfo terminated by signal $sig\n";
	}
	die "$0: sinfo exited with status $rc\n";
}

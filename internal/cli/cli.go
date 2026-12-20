package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jcftang/slurm-bank/internal/bank"
	"github.com/jcftang/slurm-bank/internal/slurm"
)

// Version is the sbank version string (overridable at build time via -ldflags).
var Version = "1.5.0"

// Main executes the sbank CLI and returns the process exit code.
func Main(args []string, out, errOut io.Writer) int {
	return MainWithService(context.Background(), args, nil, out, errOut)
}

// MainWithService executes the sbank CLI using a provided Service (or creates
// a real Slurm-backed Service if svc is nil).
func MainWithService(ctx context.Context, args []string, svc *bank.Service, out, errOut io.Writer) int {
	if len(args) == 0 {
		printTopUsage(out)
		return 1
	}

	rootFlags := newFlagSet("sbank")
	debug := rootFlags.Bool("debug", 'd', false, "enable debug mode")

	if err := rootFlags.parse(args, true, errOut); err != nil {
		if errors.Is(err, errHelp) {
			return 0
		}
		return dieErr(errOut, err.Error())
	}

	if len(rootFlags.args) == 0 {
		printTopUsage(out)
		return 1
	}

	subcmd := rootFlags.args[0]
	rest := rootFlags.args[1:]

	if svc == nil {
		clock := bank.NewRealClock()
		host := bank.NewOSHostInfo()
		audit := bank.NewFileAuditLedgerFromEnv()
		audit.Clock = clock
		audit.Host = host
		svc = &bank.Service{
			Backend: slurm.NewExecAdapter(*debug, errOut),
			Locker:  bank.NewFileLockerFromEnv(),
			Audit:   audit,
			Clock:   clock,
			Host:    host,
			Debug:   *debug,
			LogOut:  errOut,
		}
	} else if *debug {
		svcCopy := *svc
		svcCopy.Debug = true
		if svcCopy.LogOut == nil {
			svcCopy.LogOut = errOut
		}
		if ea, ok := svcCopy.Backend.(*slurm.ExecAdapter); ok {
			svcCopy.Backend = ea.WithDebug(true, svcCopy.LogOut)
		}
		svc = &svcCopy
	}

	switch subcmd {
	case "version":
		return runVersion(rest, out, errOut)
	case "time":
		return runTime(ctx, svc, rest, out, errOut)
	case "deposit":
		return runDeposit(ctx, svc, rest, out, errOut)
	case "deduct":
		return runDeduct(ctx, svc, rest, out, errOut)
	case "transfer":
		return runTransfer(ctx, svc, rest, out, errOut)
	case "audit":
		return runAudit(svc, rest, out, errOut)
	case "balance":
		return runBalance(ctx, svc, rest, out, errOut)
	case "cluster":
		return runCluster(ctx, svc, rest, out, errOut)
	case "project":
		return runProject(ctx, svc, rest, out, errOut)
	case "user":
		return runUser(ctx, svc, rest, out, errOut)
	case "submit":
		return runSubmit(ctx, svc, rest, out, errOut)
	case "refund":
		return runRefund(ctx, svc, rest, out, errOut)
	default:
		printTopUsage(out)
		return 1
	}
}

// dieUsage reports a CLI flag/usage error and prints the command's flag help.
func dieUsage(errOut io.Writer, fs *flagSet, msg string) int {
	if msg != "" {
		fmt.Fprintf(errOut, "error: %s\n", msg)
	}
	if fs != nil {
		fs.printHelp(errOut)
	}
	return 1
}

// dieErr reports a domain/runtime error without dumping flag help.
func dieErr(errOut io.Writer, msg string) int {
	if msg != "" {
		fmt.Fprintf(errOut, "error: %s\n", msg)
	}
	return 1
}

// Shared flag builders (all default to "", "cpu", or "text" — never legacy "null").
func clusterFlag(fs *flagSet, desc string) *string {
	if desc == "" {
		desc = "specify a cluster"
	}
	return fs.String("cluster", 'c', "", desc)
}

func accountFlag(fs *flagSet, desc string) *string {
	if desc == "" {
		desc = "specify a slurm account"
	}
	return fs.String("account", 'a', "", desc)
}

func userFlag(fs *flagSet, desc string) *string {
	if desc == "" {
		desc = "specify a user"
	}
	return fs.String("user", 'u', "", desc)
}

func tresFlag(fs *flagSet, def, desc string) *string {
	return fs.String("tres", 'r', def, desc)
}

func formatFlag(fs *flagSet) *string {
	return fs.String("format", 'F', "text", "output format: text, json, or csv")
}

func reasonFlag(fs *flagSet) *string {
	return fs.String("reason", 0, "", "optional audit log reason")
}

func splitSubaction(args []string) (subaction string, rest []string) {
	if len(args) > 0 && args[0] != "" && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "default", args
}

func printTopUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank project  <ARGS>
   or: sbank user     <ARGS>
   or: sbank deposit  <ARGS>
   or: sbank deduct   <ARGS>
   or: sbank transfer <ARGS>
   or: sbank balance  <ARGS>
   or: sbank audit    <ARGS>
   or: sbank time     <ARGS>
   or: sbank cluster  <ARGS>
   or: sbank submit   <ARGS>
   or: sbank refund   <ARGS>
   or: sbank version  <ARGS>

Available commands are:
    project    Manage projects, accounts, suspensions, and coordinators
    user       Manage users and per-user limits
    deposit    Deposit hours to an account
    deduct     Deduct hours from an account
    transfer   Transfer hours atomically between accounts
    balance    Show balance sheet of account(s)
    audit      Query banking audit log entries
    time       Time calculator
    cluster    Manage clusters and inspect billing weights
    submit     Wrapper to submit jobs
    refund     Refund hours for a given jobid
    version    Show version information

Try 'sbank <command> help' for details.

`)
}

// --- version ---

func runVersion(args []string, out, errOut io.Writer) int {
	action, _ := splitSubaction(args)
	switch action {
	case "default":
		fmt.Fprintln(out, Version)
		return 0
	case "help":
		fmt.Fprintln(out, "usage: sbank version")
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		fmt.Fprintln(out, "usage: sbank version")
		return 1
	}
}

// --- deposit ---

func printDepositUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank deposit -c CLUSTER -a ACCOUNT -t TIME [-r TRES] [--reason TEXT]

       TRES may be 'cpu' (default), 'gres/gpu', 'gres/gpu:<model>', 'billing', 'node', or 'license/<name>'

`)
}

func runDeposit(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "deposit":
		fs := newFlagSet("sbank deposit")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		timeStr := fs.String("time", 't', "0", "specify time in whole hours")
		tres := tresFlag(fs, "cpu", "resource to credit: cpu, gres/gpu, gres/gpu:<model>, billing, node, or license/<name>")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.Deposit(ctx, *cluster, *account, *timeStr, *tres, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "help":
		printDepositUsage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printDepositUsage(out)
		return 1
	}
}

// --- deduct ---

func printDeductUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank deduct -c CLUSTER -a ACCOUNT -t TIME [-r TRES] [--reason TEXT]

       TRES may be 'cpu' (default), 'gres/gpu', 'gres/gpu:<model>', 'billing', 'node', or 'license/<name>'

`)
}

func runDeduct(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "deduct":
		fs := newFlagSet("sbank deduct")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		timeStr := fs.String("time", 't', "0", "specify time in whole hours")
		tres := tresFlag(fs, "cpu", "resource to debit: cpu, gres/gpu, gres/gpu:<model>, billing, node, or license/<name>")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.Deduct(ctx, *cluster, *account, *timeStr, *tres, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "help":
		printDeductUsage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printDeductUsage(out)
		return 1
	}
}

// --- time ---

func printTimeUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank time calc -t TIME
   or: sbank time estimate -N NODES -n NTASKS -c CORES -t TIME
   or: sbank time estimatescript -s SCRIPT [-c CLUSTER] [-r TRES] [-v]

options for 'calc'
        -t specify time in slurm time format

options for 'estimate'
        -N specify total number of node, conflicts with ntasks
        -n specify total number of ntasks, conflicts with nodes
        -c specify total number of cores per node
        -t specify total time in hours

options for 'estimatescript'
        -s specify sbatch script name
        -c specify cluster (optional, used for billing weights or cpu-per-node)
        -r resource to estimate: cpu (default), gres/gpu, or billing
        -v verbose output

notes: for 'sbank time calc' TIME can be one of the following
       formats (integer values only):
           days-hours:minutes:seconds
           days-hours:minutes
           days-hours
           hours:minutes:seconds
           minutes:seconds
           minutes

notes: for 'estimate' and 'estimatescript' the value for time is
       in hours only

`)
}

func runTime(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printTimeUsage(out)
		return 0
	case "calc":
		fs := newFlagSet("sbank time calc")
		timeStr := fs.String("time", 't', "", "specify time in slurm time format")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if *timeStr == "" {
			return dieUsage(errOut, fs, "no time specified")
		}
		hours, err := bank.ParseSlurmTimeToHours(*timeStr)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		fmt.Fprintln(out, hours)
		return 0
	case "estimate":
		fs := newFlagSet("sbank time estimate")
		ntasks := fs.Int("ntasks", 'n', 0, "specify a total number of tasks, conflicts with nodes")
		nodes := fs.Int("nodes", 'N', 0, "specify a total number of nodes, conflicts with ntasks")
		cores := fs.Int("cores", 'c', 0, "specify a total number of cores per node")
		hours := fs.Int("time", 't', 0, "specify a total hours (Walltime)")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		est, err := svc.EstimateCPUHours(ctx, bank.EstimateRequest{
			Nodes:       *nodes,
			Tasks:       *ntasks,
			CPUsPerTask: *cores,
			Hours:       *hours,
		})
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if est.Warning != "" {
			fmt.Fprintf(errOut, "warn: %s\n", est.Warning)
		}
		fmt.Fprintln(out, est.Hours)
		return 0
	case "estimatescript":
		fs := newFlagSet("sbank time estimatescript")
		script := fs.String("scriptname", 's', "", "specify a slurm job script")
		cluster := clusterFlag(fs, "")
		tres := tresFlag(fs, "cpu", "resource to estimate: cpu, gres/gpu, or billing")
		verbose := fs.Bool("verbose", 'v', false, "verbose output")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if *script == "" {
			return dieUsage(errOut, fs, "must specify job script name")
		}
		est, err := svc.EstimateScript(ctx, *script, *cluster, *tres)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		for _, w := range est.Warnings {
			fmt.Fprintf(errOut, "warn: %s\n", w)
		}
		if *verbose {
			fmt.Fprintf(out, "Requested hours = %s\n", bank.FormatThousands(est.Hours))
		} else {
			fmt.Fprintln(out, est.Hours)
		}
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printTimeUsage(out)
		return 1
	}
}

// --- balance ---

func printBalanceUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank balance statement [-c CLUSTER] [-b ACCOUNT] [-a ACCOUNT] [-A] [-u USER] [-U] [-s yyyy-mm-dd] [-e yyyy-mm-dd] [-r TRES] [--committed] [-F FORMAT]
   or: sbank balance request [-c CLUSTER] [-a ACCOUNT] -t TIME [-r TRES] [-F FORMAT] [-v]
   or: sbank balance checkscript [-c CLUSTER] -s SCRIPT [-r TRES] [-F FORMAT] [-v]

options for 'statement'
        -c:           report on cluster 'CLUSTER' (defaults to the local cluster)
        -b:           report unformatted balance of account 'ACCOUNT'
        -a:           report balance of account 'ACCOUNT' (defaults to all accounts of the current user)
        -A:           report all accounts (defaults to all accounts of the current user)
        -U:           report only the current user's balances (defaults to all users in all accounts of the current user)
        -u:           report information for the given username, instead of the current user
        -s:           report historical user/account usage from the DBD via 'sreport', starting from yyyy-mm-dd
        -e:           optional historical end date yyyy-mm-dd (requires -s)
        --committed:  include running-job commitments (TRESRunMins) and effective available balance
        -r:           resource to report: cpu (default), gres/gpu, gres/gpu:<model>, billing, node, or license/<name>
        -F:           output format: text (default), json, or csv

options for 'request'
        -a specify account
        -t specify total time in hours
        -r resource to check
        -F output format: text, json, or csv
        -v verbose output, including current balance, requested hours and expected balance

options for 'checkscript'
        -s specify sbatch script name
        -r resource to check: cpu, gres/gpu, or billing
        -F output format: text, json, or csv
        -v verbose output, including current balance, requested hours and expected balance

common options
        -c specify cluster (defaults to the local cluster)

`)
}

func finishBalanceCheck(res bank.BalanceCheckResult, fmtNorm string, verbose bool, out, errOut io.Writer) int {
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "warn: %s\n", w)
	}
	if err := bank.FormatBalanceCheck(res, fmtNorm, verbose, out); err != nil {
		return dieErr(errOut, err.Error())
	}
	if !res.Sufficient {
		if fmtNorm == "text" && !verbose {
			fmt.Fprintf(errOut, "warn: The account does not have enough time to complete your request\n")
		}
		return 1
	}
	return 0
}

func runBalance(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printBalanceUsage(out)
		return 0
	case "statement":
		fs := newFlagSet("sbank balance statement")
		account := accountFlag(fs, "")
		account2 := fs.String("account2", 'b', "", "specify a slurm account for unformatted balance")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "specify a username")
		startDate := fs.String("startdate", 's', "", "specify a start-date yyyy-mm-dd")
		endDate := fs.String("enddate", 'e', "", "specify an end-date yyyy-mm-dd (requires -s)")
		tres := tresFlag(fs, "cpu", "resource to report: cpu, gres/gpu, gres/gpu:<model>, billing, node, or license/<name>")
		format := formatFlag(fs)
		all := fs.Bool("all", 'A', false, "show all users in the account")
		userOnly := fs.Bool("useronly", 'U', false, "show only the current user")
		committed := fs.Bool("committed", 0, false, "include running-job commitments and effective available balance")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		report, err := svc.BalanceStatement(ctx, bank.StatementOptions{
			Cluster:       *cluster,
			Account:       *account,
			RawAccount:    *account2,
			User:          *username,
			StartDate:     *startDate,
			EndDate:       *endDate,
			All:           *all,
			UserOnly:      *userOnly,
			ShowCommitted: *committed,
			TRES:          *tres,
		})
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatBalanceReport(report, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "request":
		fs := newFlagSet("sbank balance request")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		reqHours := fs.Int("time", 't', 0, "specify time in hours")
		tres := tresFlag(fs, "cpu", "resource to check: cpu, gres/gpu, gres/gpu:<model>, billing, node, or license/<name>")
		format := formatFlag(fs)
		verbose := fs.Bool("verbose", 'v', false, "verbose output, including current balance, requested hours and expected balance")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		res, err := svc.BalanceRequest(ctx, bank.BalanceCheckRequest{
			Cluster:        *cluster,
			Account:        *account,
			RequestedHours: *reqHours,
			TRES:           *tres,
		})
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		return finishBalanceCheck(res, fmtNorm, *verbose, out, errOut)
	case "checkscript":
		fs := newFlagSet("sbank balance checkscript")
		script := fs.String("scriptname", 's', "", "specify a slurm job script")
		cluster := clusterFlag(fs, "")
		tres := tresFlag(fs, "cpu", "resource to check: cpu, gres/gpu, gres/gpu:<model>, or billing")
		format := formatFlag(fs)
		verbose := fs.Bool("verbose", 'v', false, "verbose output, including current balance, requested hours and expected balance")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		res, err := svc.BalanceCheckScript(ctx, *script, *cluster, *tres)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		return finishBalanceCheck(res, fmtNorm, *verbose, out, errOut)
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printBalanceUsage(out)
		return 1
	}
}

// --- cluster ---

func printClusterUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank cluster list [-a] [-F FORMAT]
   or: sbank cluster cpupernode [-m] [-c CLUSTER]
   or: sbank cluster create -c CLUSTER
   or: sbank cluster delete -c CLUSTER
   or: sbank cluster cpuhrs [-c CLUSTER] [-F FORMAT]
   or: sbank cluster weights [-c CLUSTER] [-p PARTITION] [-F FORMAT]

`)
}

func runCluster(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printClusterUsage(out)
		return 0
	case "list":
		fs := newFlagSet("sbank cluster list")
		all := fs.Bool("all", 'a', false, "show all clusters")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		var clusters []string
		if *all {
			clusters, err = svc.ClusterListAll(ctx)
		} else {
			var c string
			c, err = svc.ClusterLocal(ctx)
			if err == nil {
				clusters = []string{c}
			}
		}
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatClusterList(clusters, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "create":
		fs := newFlagSet("sbank cluster create")
		cluster := clusterFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ClusterCreate(ctx, *cluster); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "delete":
		fs := newFlagSet("sbank cluster delete")
		cluster := clusterFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ClusterDelete(ctx, *cluster); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "cpupernode":
		fs := newFlagSet("sbank cluster cpupernode")
		min := fs.Bool("min", 'm', false, "return lowest value of cpu per node")
		cluster := clusterFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		cpus, err := svc.ClusterCPUPerNode(ctx, *cluster, *min)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		fmt.Fprintln(out, cpus)
		return 0
	case "cpuhrs":
		fs := newFlagSet("sbank cluster cpuhrs")
		cluster := clusterFlag(fs, "")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		c := *cluster
		if c == "" {
			var err error
			c, err = svc.ClusterLocal(ctx)
			if err != nil || c == "" {
				return dieErr(errOut, "no cluster specified, and unable to determine local cluster")
			}
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		var allRows []bank.ClusterCapacityRow
		for _, interval := range []string{"year", "month", "week", "day"} {
			rows, err := svc.ClusterCapacity(ctx, c, "", interval)
			if err != nil {
				return dieErr(errOut, err.Error())
			}
			allRows = append(allRows, rows...)
		}
		if err := bank.FormatClusterCapacity(allRows, "hours", fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "weights":
		fs := newFlagSet("sbank cluster weights")
		cluster := clusterFlag(fs, "")
		partition := fs.String("partition", 'p', "", "specify a partition")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		rows, err := svc.ClusterBillingWeights(ctx, *cluster, *partition)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatBillingWeights(rows, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printClusterUsage(out)
		return 1
	}
}

// --- project ---

func printProjectUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank project create -c CLUSTER -a ACCOUNT [--parent PARENT] [--org ORG] [--desc TEXT] [--qos QOS] [--defaultqos QOS] [--fairshare N]
   or: sbank project modify -c CLUSTER -a ACCOUNT [--parent PARENT] [--org ORG] [--desc TEXT] [--qos QOS] [--defaultqos QOS] [--fairshare N] [--maxjobs N] [--maxsubmit N] [--grptres SPEC]
   or: sbank project delete -c CLUSTER -a ACCOUNT [--parent PARENT]
   or: sbank project list [-c CLUSTER] [-v] [-F FORMAT]
   or: sbank project useradd -c CLUSTER -a ACCOUNT -u USER [-s] [--partition PART] [--qos QOS] [--fairshare N] [--maxtresmins SPEC]
   or: sbank project userdel -c CLUSTER -a ACCOUNT -u USER
   or: sbank project expire -c CLUSTER -a ACCOUNT [-r TRES|all] [--reason TEXT]
   or: sbank project suspend -c CLUSTER -a ACCOUNT [--reason TEXT]
   or: sbank project resume -c CLUSTER -a ACCOUNT [--reason TEXT]
   or: sbank project coordinator add -a ACCOUNT -u USER
   or: sbank project coordinator del -a ACCOUNT -u USER
   or: sbank project coordinator list [-a ACCOUNT] [-F FORMAT]

`)
}

func runProject(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printProjectUsage(out)
		return 0
	case "create":
		fs := newFlagSet("sbank project create")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		parent := fs.String("parent", 0, "", "parent account (default: root)")
		org := fs.String("org", 0, "", "organization metadata")
		desc := fs.String("desc", 0, "", "account description")
		qos := fs.String("qos", 0, "", "allowed QOS list")
		defaultQOS := fs.String("defaultqos", 0, "", "default QOS")
		fairshare := fs.String("fairshare", 0, "", "fairshare weight or 'parent'")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectCreate(ctx, bank.ProjectCreateOptions{
			Cluster:     *cluster,
			Account:     *account,
			Parent:      *parent,
			Org:         *org,
			Description: *desc,
			QOS:         *qos,
			DefaultQOS:  *defaultQOS,
			Fairshare:   *fairshare,
		}); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "modify":
		fs := newFlagSet("sbank project modify")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		parent := fs.String("parent", 0, "", "new parent account")
		org := fs.String("org", 0, "", "organization metadata")
		desc := fs.String("desc", 0, "", "account description")
		qos := fs.String("qos", 0, "", "allowed QOS list")
		defaultQOS := fs.String("defaultqos", 0, "", "default QOS")
		fairshare := fs.String("fairshare", 0, "", "fairshare weight or 'parent'")
		maxJobs := fs.String("maxjobs", 0, "", "MaxJobs limit (or -1 to clear)")
		maxSubmit := fs.String("maxsubmit", 0, "", "MaxSubmitJobs limit (or -1 to clear)")
		grpTRES := fs.String("grptres", 0, "", "GrpTRES concurrent limit spec (e.g. cpu=64,gres/gpu=4)")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectModify(ctx, bank.ProjectModifyOptions{
			Cluster:       *cluster,
			Account:       *account,
			Parent:        *parent,
			Org:           *org,
			Description:   *desc,
			QOS:           *qos,
			DefaultQOS:    *defaultQOS,
			Fairshare:     *fairshare,
			MaxJobs:       *maxJobs,
			MaxSubmitJobs: *maxSubmit,
			GrpTRES:       *grpTRES,
		}); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "delete":
		fs := newFlagSet("sbank project delete")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		parent := fs.String("parent", 0, "", "parent account (default: root)")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectDelete(ctx, *cluster, *account, *parent); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "list":
		fs := newFlagSet("sbank project list")
		cluster := clusterFlag(fs, "")
		verbose := fs.Bool("verbose", 'v', false, "verbose output")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		rows, rawText, err := svc.ProjectList(ctx, *cluster, *verbose, fmtNorm != "text")
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatProjects(rows, rawText, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "useradd":
		fs := newFlagSet("sbank project useradd")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		setDefault := fs.Bool("setdefault", 's', true, "toggle setting it as the DefaultAccount for the user")
		partition := fs.String("partition", 0, "", "optional partition scope")
		qos := fs.String("qos", 0, "", "allowed QOS list")
		fairshare := fs.String("fairshare", 0, "", "fairshare weight or 'parent'")
		maxTRESMins := fs.String("maxtresmins", 0, "", "per-user MaxTRESMins spec")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectUserAddWithOptions(ctx, bank.ProjectUserAddOptions{
			Cluster:     *cluster,
			Account:     *account,
			Username:    *username,
			SetDefault:  *setDefault,
			Partition:   *partition,
			QOS:         *qos,
			Fairshare:   *fairshare,
			MaxTRESMins: *maxTRESMins,
		}); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "userdel":
		fs := newFlagSet("sbank project userdel")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectUserDel(ctx, *cluster, *account, *username); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "expire":
		fs := newFlagSet("sbank project expire")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		tres := tresFlag(fs, "cpu", "resource to expire: cpu, gres/gpu, gres/gpu:<model>, billing, node, license/<name>, or all")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectExpireWithOptions(ctx, *cluster, *account, *tres, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "suspend":
		fs := newFlagSet("sbank project suspend")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectSuspend(ctx, *cluster, *account, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "resume":
		fs := newFlagSet("sbank project resume")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectResume(ctx, *cluster, *account, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "coordinator":
		return runProjectCoordinator(ctx, svc, rest, out, errOut)
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printProjectUsage(out)
		return 1
	}
}

func runProjectCoordinator(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	sub, rest := splitSubaction(args)
	switch sub {
	case "add":
		fs := newFlagSet("sbank project coordinator add")
		account := accountFlag(fs, "")
		username := userFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectCoordinatorAdd(ctx, *account, *username); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "del", "delete":
		fs := newFlagSet("sbank project coordinator del")
		account := accountFlag(fs, "")
		username := userFlag(fs, "")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.ProjectCoordinatorDel(ctx, *account, *username); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "list":
		fs := newFlagSet("sbank project coordinator list")
		account := accountFlag(fs, "optional slurm account filter")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		rows, err := svc.ProjectCoordinators(ctx, *account)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatCoordinators(rows, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	default:
		if sub == "default" || sub == "help" {
			printProjectUsage(out)
			return 0
		}
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", sub)
		printProjectUsage(out)
		return 1
	}
}

// --- user ---

func printUserUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank user create -c CLUSTER -a ACCOUNT -u USER [--defaultaccount ACCT] [--adminlevel LEVEL] [--qos QOS] [--fairshare N]
   or: sbank user delete -c CLUSTER -u USER [-a ACCOUNT]
   or: sbank user modify -c CLUSTER -u USER [-a ACCOUNT] [--defaultaccount ACCT] [--adminlevel LEVEL] [--qos QOS] [--defaultqos QOS] [--fairshare N] [--maxjobs N] [--maxsubmit N] [--maxtresmins SPEC]
   or: sbank user list [-c CLUSTER] [-a ACCOUNT] [-u USER] [-v] [-F FORMAT]
   or: sbank user account [-c CLUSTER] [-u USER] [-v] [-F FORMAT]

`)
}

func runUser(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printUserUsage(out)
		return 0
	case "create":
		fs := newFlagSet("sbank user create")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		defaultAcct := fs.String("defaultaccount", 0, "", "default account")
		adminLevel := fs.String("adminlevel", 0, "", "admin level: None, Operator, or Administrator")
		qos := fs.String("qos", 0, "", "allowed QOS list")
		fairshare := fs.String("fairshare", 0, "", "fairshare weight or 'parent'")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.UserCreateWithOptions(ctx, bank.UserCreateOptions{
			Cluster:        *cluster,
			Account:        *account,
			Username:       *username,
			DefaultAccount: *defaultAcct,
			AdminLevel:     *adminLevel,
			QOS:            *qos,
			Fairshare:      *fairshare,
		}); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "delete":
		fs := newFlagSet("sbank user delete")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		account := accountFlag(fs, "optional account scope")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.UserDelete(ctx, *cluster, *account, *username); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "modify":
		fs := newFlagSet("sbank user modify")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		account := accountFlag(fs, "optional account scope")
		defaultAcct := fs.String("defaultaccount", 0, "", "default account")
		adminLevel := fs.String("adminlevel", 0, "", "admin level: None, Operator, or Administrator")
		qos := fs.String("qos", 0, "", "allowed QOS list")
		defaultQOS := fs.String("defaultqos", 0, "", "default QOS")
		fairshare := fs.String("fairshare", 0, "", "fairshare weight or 'parent'")
		maxJobs := fs.String("maxjobs", 0, "", "MaxJobs limit (or -1 to clear)")
		maxSubmit := fs.String("maxsubmit", 0, "", "MaxSubmitJobs limit (or -1 to clear)")
		maxTRESMins := fs.String("maxtresmins", 0, "", "per-user MaxTRESMins spec")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.UserModify(ctx, bank.UserModifyOptions{
			Cluster:        *cluster,
			Account:        *account,
			Username:       *username,
			DefaultAccount: *defaultAcct,
			AdminLevel:     *adminLevel,
			QOS:            *qos,
			DefaultQOS:     *defaultQOS,
			Fairshare:      *fairshare,
			MaxJobs:        *maxJobs,
			MaxSubmitJobs:  *maxSubmit,
			MaxTRESMins:    *maxTRESMins,
		}); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "list":
		fs := newFlagSet("sbank user list")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		verbose := fs.Bool("verbose", 'v', false, "verbose output")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		rows, rawText, err := svc.UserList(ctx, *cluster, *account, *username, *verbose, fmtNorm != "text")
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatUsers(rows, rawText, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "account":
		fs := newFlagSet("sbank user account")
		cluster := clusterFlag(fs, "")
		username := userFlag(fs, "")
		verbose := fs.Bool("verbose", 'v', false, "verbose output")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		res, err := svc.UserAccount(ctx, *cluster, *username, *verbose && fmtNorm == "text")
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if err := bank.FormatUserAccount(res, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printUserUsage(out)
		return 1
	}
}

// --- submit ---

func printSubmitUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank submit -s SCRIPT

`)
}

func runSubmit(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "submit":
		fs := newFlagSet("sbank submit")
		script := fs.String("scriptname", 's', "", "specify a slurm job script")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.Submit(ctx, *script, out, errOut); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "help":
		printSubmitUsage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printSubmitUsage(out)
		return 1
	}
}

// --- refund ---

func printRefundUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank refund job [-c CLUSTER] [-a ACCOUNT] -j JOBID [-r TRES] [--reason TEXT] [--force]

`)
}

func runRefund(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "help":
		printRefundUsage(out)
		return 0
	case "job":
		fs := newFlagSet("sbank refund job")
		jobIDStr := fs.String("jobid", 'j', "0", "specify a jobid")
		account := accountFlag(fs, "")
		cluster := clusterFlag(fs, "")
		tres := tresFlag(fs, "cpu", "resource to refund: cpu, gres/gpu, gres/gpu:<model>, billing, node, or license/<name>")
		reason := reasonFlag(fs)
		forced := fs.Bool("force", 0, false, "override duplicate refund check")
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		jobID, err := strconv.ParseInt(*jobIDStr, 10, 64)
		if err != nil {
			return dieUsage(errOut, fs, fmt.Sprintf("invalid jobid: %s", *jobIDStr))
		}
		if err := svc.RefundJobWithOptions(ctx, *cluster, *account, jobID, *tres, *reason, *forced); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printRefundUsage(out)
		return 1
	}
}

// --- transfer ---

func printTransferUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank transfer -c CLUSTER --from ACCOUNT --to ACCOUNT -t TIME [-r TRES] [--reason TEXT]

       TRES may be 'cpu' (default), 'gres/gpu', 'gres/gpu:<model>', 'billing', 'node', or 'license/<name>'

`)
}

func runTransfer(ctx context.Context, svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "transfer":
		fs := newFlagSet("sbank transfer")
		cluster := clusterFlag(fs, "")
		fromAcct := fs.String("from", 0, "", "source slurm account")
		toAcct := fs.String("to", 0, "", "destination slurm account")
		timeStr := fs.String("time", 't', "0", "specify time in whole hours")
		tres := tresFlag(fs, "cpu", "resource to transfer")
		reason := reasonFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		if err := svc.Transfer(ctx, *cluster, *fromAcct, *toAcct, *timeStr, *tres, *reason); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "help":
		printTransferUsage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printTransferUsage(out)
		return 1
	}
}

// --- audit ---

func printAuditUsage(w io.Writer) {
	fmt.Fprint(w, `usage: sbank audit [list] [-c CLUSTER] [-a ACCOUNT] [-r TRES] [--op OP] [-s START] [-e END] [-n LIMIT] [-F FORMAT]

       Reads entries from SLURMBANK_AUDIT_LOG.
       START/END accept yyyy-mm-dd or RFC3339 timestamps.

`)
}

func runAudit(svc *bank.Service, args []string, out, errOut io.Writer) int {
	action, rest := splitSubaction(args)
	switch action {
	case "default", "list":
		fs := newFlagSet("sbank audit list")
		cluster := clusterFlag(fs, "filter by cluster")
		account := accountFlag(fs, "filter by account")
		tres := tresFlag(fs, "", "filter by TRES")
		op := fs.String("op", 0, "", "filter by operation (deposit, deduct, refund, expire, transfer_out, transfer_in, suspend, resume)")
		startDate := fs.String("startdate", 's', "", "start date (yyyy-mm-dd or RFC3339)")
		endDate := fs.String("enddate", 'e', "", "end date (yyyy-mm-dd or RFC3339)")
		limit := fs.Int("limit", 'n', 0, "show at most the last N matching entries")
		format := formatFlag(fs)
		if err := fs.parse(rest, false, errOut); err != nil {
			if errors.Is(err, errHelp) {
				return 0
			}
			return dieUsage(errOut, fs, err.Error())
		}
		fmtNorm, err := bank.ValidateOutputFormat(*format)
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		res, err := svc.QueryAudit(bank.AuditFilter{
			Cluster:   *cluster,
			Account:   *account,
			TRES:      *tres,
			Op:        *op,
			StartDate: *startDate,
			EndDate:   *endDate,
			Limit:     int(*limit),
		})
		if err != nil {
			return dieErr(errOut, err.Error())
		}
		if res.SkippedLines > 0 {
			fmt.Fprintf(errOut, "warn: skipped %d malformed or unparseable audit log line(s)\n", res.SkippedLines)
		}
		if err := bank.FormatAudit(res.Entries, fmtNorm, out); err != nil {
			return dieErr(errOut, err.Error())
		}
		return 0
	case "help":
		printAuditUsage(out)
		return 0
	default:
		fmt.Fprintf(errOut, "warn: Unknown subcommand: '%s'\n", action)
		printAuditUsage(out)
		return 1
	}
}

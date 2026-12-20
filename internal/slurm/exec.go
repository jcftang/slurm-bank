package slurm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Runner executes external Slurm commands. It is the internal seam used by
// ExecAdapter for unit testing CLI flag formatting and output parsing.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)
	LookPath(file string) (string, error)
}

// ExecRunner runs real Slurm commands via os/exec.
type ExecRunner struct {
	Debug  bool
	LogOut io.Writer
}

func (r *ExecRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (r *ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	if r.Debug && r.LogOut != nil {
		fmt.Fprintf(r.LogOut, "DEBUG: exec %s %s\n", name, strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

var (
	reSinfoCluster = regexp.MustCompile(`^CLUSTER:\s*(\S+)`)
	reSinfoCPUs    = regexp.MustCompile(`^\d+/\d+/\d+/(\d+)`)
	reNumber       = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
)

// ExecAdapter implements Backend by executing Slurm CLI binaries via Runner.
// All Slurm flag formatting, pipe-delimited parsing, CLUSTER: header filtering,
// seconds-to-minutes normalization, and stderr propagation live here.
type ExecAdapter struct {
	runner   Runner
	sacctmgr string
	sshare   string
	scontrol string
	sinfo    string
	sreport  string
	sacct    string
	sbatch   string
}

var _ Backend = (*ExecAdapter)(nil)

// NewExecAdapter constructs an ExecAdapter backed by ExecRunner and *_BIN env overrides.
func NewExecAdapter(debug bool, logOut io.Writer) *ExecAdapter {
	return &ExecAdapter{
		runner:   &ExecRunner{Debug: debug, LogOut: logOut},
		sacctmgr: envOr("SACCTMGR_BIN", "sacctmgr"),
		sshare:   envOr("SSHARE_BIN", "sshare"),
		scontrol: envOr("SCONTROL_BIN", "scontrol"),
		sinfo:    envOr("SINFO_BIN", "sinfo"),
		sreport:  envOr("SREPORT_BIN", "sreport"),
		sacct:    envOr("SACCT_BIN", "sacct"),
		sbatch:   envOr("SBATCH_BIN", "sbatch"),
	}
}

// NewExecAdapterWithRunner constructs an ExecAdapter using a custom Runner (internal seam for unit tests).
func NewExecAdapterWithRunner(r Runner) *ExecAdapter {
	return &ExecAdapter{
		runner:   r,
		sacctmgr: envOr("SACCTMGR_BIN", "sacctmgr"),
		sshare:   envOr("SSHARE_BIN", "sshare"),
		scontrol: envOr("SCONTROL_BIN", "scontrol"),
		sinfo:    envOr("SINFO_BIN", "sinfo"),
		sreport:  envOr("SREPORT_BIN", "sreport"),
		sacct:    envOr("SACCT_BIN", "sacct"),
		sbatch:   envOr("SBATCH_BIN", "sbatch"),
	}
}

// WithDebug returns a shallow copy of ExecAdapter with debug logging enabled when supported.
func (e *ExecAdapter) WithDebug(debug bool, logOut io.Writer) *ExecAdapter {
	cp := *e
	if er, ok := e.runner.(*ExecRunner); ok {
		rcp := *er
		rcp.Debug = debug
		if logOut != nil {
			rcp.LogOut = logOut
		}
		cp.runner = &rcp
	}
	return &cp
}

func (e *ExecAdapter) requireBinary(bin, reason string) error {
	if _, err := e.runner.LookPath(bin); err != nil {
		if reason != "" {
			return fmt.Errorf("unable to find %s; %s", bin, reason)
		}
		return fmt.Errorf("unable to find %s. Is slurm installed?", bin)
	}
	return nil
}

func wrapStderr(msg string, stderr []byte) error {
	if s := strings.TrimSpace(string(stderr)); s != "" {
		return fmt.Errorf("%s: %s", msg, s)
	}
	return fmt.Errorf("%s", msg)
}

func wrapStderrErr(msg string, stderr []byte, err error) error {
	if s := strings.TrimSpace(string(stderr)); s != "" {
		return fmt.Errorf("%s: %s: %w", msg, s, err)
	}
	return fmt.Errorf("%s: %w", msg, err)
}

func parseNonNegInt(value, label string) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf("unexpected non-numeric %s '%s'", label, value)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, fmt.Errorf("unexpected non-numeric %s '%s'", label, value)
		}
	}
	norm := strings.TrimLeft(value, "0")
	if norm == "" {
		norm = "0"
	}
	v, err := strconv.ParseInt(norm, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s '%s' exceeds the largest value this sbank version can safely calculate", label, norm)
	}
	return v, nil
}

func roundFloatStr(s string) int64 {
	if !reNumber.MatchString(s) {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(f))
}

func extractTRESValue(list, tres string) (value string, found bool, err error) {
	prefix := tres + "="
	count := 0
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, prefix) {
			count++
			value = part[len(prefix):]
		}
	}
	if count > 1 {
		return "", false, fmt.Errorf("duplicate %s entries in Slurm TRES data", tres)
	}
	if count == 1 {
		return value, true, nil
	}
	return "", false, nil
}

func parseCSVItems(raw string) []string {
	var items []string
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		if s != "" {
			items = append(items, s)
		}
	}
	return items
}

func parseShowConfigKV(raw []byte) (last map[string]string, first map[string]string) {
	last = make(map[string]string)
	first = make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		last[key] = val
		if _, exists := first[key]; !exists {
			first[key] = val
		}
	}
	return last, first
}

func appendPolicyArgs(args []string, p PolicyFields) []string {
	if p.Parent != "" {
		args = append(args, "Parent="+p.Parent)
	}
	if p.Org != "" {
		args = append(args, "Organization="+p.Org)
	}
	if p.Description != "" {
		args = append(args, "Description="+p.Description)
	}
	if p.Partition != "" {
		args = append(args, "partition="+p.Partition)
	}
	if p.DefaultAccount != "" {
		args = append(args, "DefaultAccount="+p.DefaultAccount)
	}
	if p.AdminLevel != "" {
		args = append(args, "AdminLevel="+p.AdminLevel)
	}
	if p.QOS != "" {
		args = append(args, "QOS="+p.QOS)
	}
	if p.DefaultQOS != "" {
		args = append(args, "DefaultQOS="+p.DefaultQOS)
	}
	if p.Fairshare != "" {
		args = append(args, "Fairshare="+p.Fairshare)
	}
	if p.MaxJobs != "" {
		args = append(args, "MaxJobs="+p.MaxJobs)
	}
	if p.MaxSubmitJobs != "" {
		args = append(args, "MaxSubmitJobs="+p.MaxSubmitJobs)
	}
	if p.GrpTRES != "" {
		args = append(args, "GrpTRES="+p.GrpTRES)
	}
	if p.MaxTRESMins != "" {
		args = append(args, "MaxTRESMins="+p.MaxTRESMins)
	}
	return args
}

func (e *ExecAdapter) LocalCluster(ctx context.Context) (string, error) {
	out, stderr, err := e.runner.Run(ctx, e.scontrol, "show", "config")
	if err != nil {
		return "", wrapStderrErr("Unable to run scontrol", stderr, err)
	}
	last, _ := parseShowConfigKV(out)
	rawName := last["clustername"]
	fields := strings.Fields(rawName)
	if len(fields) == 0 {
		return "", fmt.Errorf("unable to determine local cluster")
	}
	return fields[0], nil
}

func (e *ExecAdapter) ClusterConfig(ctx context.Context, cluster string) (Config, error) {
	if err := e.requireBinary(e.scontrol, "scontrol is required to verify TRES accounting enforcement"); err != nil {
		return Config{}, err
	}
	out, stderr, err := e.runner.Run(ctx, e.scontrol, "-M", cluster, "show", "config")
	if err != nil {
		return Config{}, wrapStderr(fmt.Sprintf("unable to read slurm.conf state from cluster %s", cluster), stderr)
	}
	_, first := parseShowConfigKV(out)
	return Config{
		ClusterName:              first["clustername"],
		PriorityType:             strings.ToLower(first["prioritytype"]),
		AccountingStorageTRES:    parseCSVItems(strings.ToLower(first["accountingstoragetres"])),
		AccountingStorageEnforce: parseCSVItems(strings.ToLower(first["accountingstorageenforce"])),
	}, nil
}

func (e *ExecAdapter) ListClusters(ctx context.Context) ([]string, error) {
	out, stderr, err := e.runner.Run(ctx, e.sacctmgr, "-n", "list", "cluster", "format=cluster%30")
	if err != nil {
		return nil, wrapStderrErr("Unable to run sacctmgr", stderr, err)
	}
	var clusters []string
	for _, line := range strings.Split(string(out), "\n") {
		if c := strings.TrimSpace(line); c != "" {
			clusters = append(clusters, c)
		}
	}
	return clusters, nil
}

func (e *ExecAdapter) ClusterTRES(ctx context.Context, cluster string) (string, error) {
	out, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-nP", "list", "cluster",
		"Names="+cluster,
		"Format=Cluster,TRES%1000",
	)
	if err != nil {
		return "", wrapStderr(fmt.Sprintf("unable to read tracked TRES for cluster %s", cluster), stderr)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return "", fmt.Errorf("expected exactly one cluster record for %s; found %d", cluster, len(lines))
	}
	fields := strings.SplitN(lines[0], "|", 2)
	if len(fields) < 2 {
		return "", nil
	}
	return fields[1], nil
}

func (e *ExecAdapter) CreateCluster(ctx context.Context, cluster string) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, "-i", "create", "cluster", cluster)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to create cluster %s", cluster), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) DeleteCluster(ctx context.Context, cluster string) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, "-i", "delete", "cluster", cluster)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to delete cluster %s", cluster), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) NodeCPURange(ctx context.Context, cluster string) (minCPUs, maxCPUs int64, err error) {
	args := []string{"-h", "--format", "%c %P"}
	if cluster != "" {
		// Preserve historical no-space -M<cluster> contract (t/functional.sh).
		args = append(args, "-M"+cluster)
	}
	out, stderr, err := e.runner.Run(ctx, e.sinfo, args...)
	if err != nil {
		return 0, 0, wrapStderr("failed to query sinfo for CPUs per node", stderr)
	}

	found := false
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		raw := strings.TrimSuffix(fields[0], "+")
		n, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil || n < 0 {
			continue
		}
		if !found {
			minCPUs, maxCPUs = n, n
			found = true
			continue
		}
		if n < minCPUs {
			minCPUs = n
		}
		if n > maxCPUs {
			maxCPUs = n
		}
	}
	if !found {
		return 0, 0, fmt.Errorf("unable to determine integer CPUs per node from sinfo output: ")
	}
	return minCPUs, maxCPUs, nil
}

func (e *ExecAdapter) PartitionCores(ctx context.Context, cluster, partition string) ([]ClusterCores, error) {
	args := []string{"-o", "%C", "-h"}
	if cluster != "" {
		args = append(args, "-M", cluster)
	}
	if partition != "" {
		args = append(args, "-p", partition)
	}
	raw, stderr, err := e.runner.Run(ctx, e.sinfo, args...)
	if err != nil {
		return nil, wrapStderrErr("Unable to run sinfo", stderr, err)
	}

	var rows []ClusterCores
	curCluster := cluster
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if m := reSinfoCluster.FindStringSubmatch(line); m != nil {
			curCluster = m[1]
			continue
		}
		if strings.HasPrefix(line, "CPUS") || strings.TrimSpace(line) == "" {
			continue
		}
		m := reSinfoCPUs.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("Unable to read the number of cores")
		}
		nCores, perr := strconv.ParseInt(m[1], 10, 64)
		if perr != nil || nCores <= 0 {
			return nil, fmt.Errorf("Unable to read the number of cores")
		}
		rows = append(rows, ClusterCores{Cluster: curCluster, Cores: nCores})
	}
	return rows, nil
}

func parseBillingWeightSpec(spec string) map[string]float64 {
	weights := make(map[string]float64)
	for _, item := range strings.Split(spec, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(item), "=")
		if !ok {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || f < 0 {
			continue
		}
		weights[strings.ToLower(strings.TrimSpace(k))] = f
	}
	return weights
}

func (e *ExecAdapter) PartitionBillingWeights(ctx context.Context, cluster, partition string) ([]BillingWeight, error) {
	args := []string{"-M", cluster, "-o", "show", "partition"}
	if partition != "" {
		args = append(args, partition)
	}
	raw, stderr, err := e.runner.Run(ctx, e.scontrol, args...)
	if err != nil {
		return nil, wrapStderrErr(fmt.Sprintf("failed to query partition billing weights on %s", cluster), stderr, err)
	}

	var rows []BillingWeight
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER:") {
			continue
		}
		row := BillingWeight{Cluster: cluster}
		for _, tok := range strings.Fields(line) {
			k, v, ok := strings.Cut(tok, "=")
			if !ok {
				continue
			}
			switch k {
			case "PartitionName":
				row.Partition = v
			case "Default":
				row.Default = strings.EqualFold(v, "YES")
			case "TRESBillingWeights":
				row.Spec = v
				row.Weights = parseBillingWeightSpec(v)
			}
		}
		if row.Partition != "" {
			if row.Weights == nil {
				row.Weights = map[string]float64{}
			}
			rows = append(rows, row)
		}
	}
	if rows == nil {
		rows = []BillingWeight{}
	}
	return rows, nil
}

func (e *ExecAdapter) AccountRecord(ctx context.Context, cluster, account string) (Account, error) {
	out, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-nP", "list", "associations",
		"Clusters="+cluster,
		"Accounts="+account,
		"Format=Account,User,Partition,ParentName,ID,GrpCPUMins,GrpTRESMins%1000",
		"WOPLimits",
	)
	if err != nil {
		return Account{}, wrapStderr(fmt.Sprintf("unable to read account %s on cluster %s", account, cluster), stderr)
	}

	var matched []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) >= 7 && fields[1] == "" && fields[2] == "" {
			matched = append(matched, line)
		}
	}
	if len(matched) != 1 {
		return Account{}, fmt.Errorf("expected exactly one account-level association for %s on %s; found %d", account, cluster, len(matched))
	}

	fields := strings.Split(matched[0], "|")
	if fields[0] == "" {
		return Account{}, fmt.Errorf("unexpected empty account name in association record for %s on %s", account, cluster)
	}
	assocID, err := parseNonNegInt(fields[4], "account association ID")
	if err != nil {
		return Account{}, err
	}
	return Account{
		Name:            fields[0],
		ParentName:      fields[3],
		AssocID:         assocID,
		CPULimitField:   fields[5],
		TRESLimitsField: fields[6],
	}, nil
}

func (e *ExecAdapter) SetAccountLimits(ctx context.Context, cluster, account string, updates []LimitUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	var setArgs []string
	var tresPairs []string
	for _, u := range updates {
		if u.TRES == "cpu" {
			setArgs = append(setArgs, fmt.Sprintf("GrpCPUMins=%d", u.Mins))
		} else {
			tresPairs = append(tresPairs, fmt.Sprintf("%s=%d", u.TRES, u.Mins))
		}
	}
	if len(tresPairs) > 0 {
		setArgs = append(setArgs, "GrpTRESMins="+strings.Join(tresPairs, ","))
	}
	args := []string{"-i", "modify", "account", "account=" + account, "set"}
	args = append(args, setArgs...)
	args = append(args, "where", "cluster="+cluster)

	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		label := "limit"
		if len(updates) == 1 {
			if updates[0].TRES == "cpu" {
				label = "CPU limit"
			} else {
				label = updates[0].TRES + " limit"
			}
		}
		return wrapStderr(fmt.Sprintf("failed to update %s for account %s", label, account), stderr)
	}
	return nil
}

func (e *ExecAdapter) AccountLimits(ctx context.Context, cluster, tres string) (map[string]string, error) {
	limitFormat := "format=Account,User,GrpCPUMins"
	if tres != "cpu" {
		limitFormat = "format=Account,User,GrpTRESMins%1000"
	}
	out, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"list", "association",
		"cluster="+cluster,
		limitFormat,
		"-p", "-n",
	)
	if err != nil {
		return nil, wrapStderrErr("Unable to run sacctmgr", stderr, err)
	}
	limits := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 3 || parts[0] == "" || parts[1] != "" {
			continue
		}
		acct := strings.ToUpper(parts[0])
		limits[acct] = parts[2]
	}
	return limits, nil
}

func (e *ExecAdapter) AccountUsers(ctx context.Context, cluster, account, user string) ([]AccountUser, error) {
	args := []string{
		"list", "accounts", "withassoc", "-np",
		"clusters=" + cluster,
		"format=Account,User",
	}
	if account != "" {
		args = append(args, "accounts="+account)
	}
	if user != "" {
		args = append(args, "users="+user)
	}
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return nil, wrapStderrErr("Unable to run sacctmgr", stderr, err)
	}
	var rows []AccountUser
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			continue
		}
		rows = append(rows, AccountUser{
			Account: strings.ToUpper(parts[0]),
			User:    parts[1],
		})
	}
	return rows, nil
}

func (e *ExecAdapter) LiveShareState(ctx context.Context, cluster, account string, assocID int64) (ShareState, error) {
	if err := e.requireBinary(e.sshare, "sshare is required for safe TRES accounting"); err != nil {
		return ShareState{}, err
	}
	out, stderr, err := e.runner.Run(ctx, e.sshare,
		"-M", cluster,
		"-A", account,
		"-a", "-n", "-P",
		"-o", "ID,User,GrpTRESMins,GrpTRESRaw,TRESRunMins",
	)
	if err != nil {
		return ShareState{}, wrapStderr(fmt.Sprintf("unable to read live usage from sshare for %s on %s; TRES banking requires priority/multifactor", account, cluster), stderr)
	}

	idStr := strconv.FormatInt(assocID, 10)
	var matched [][]string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER:") {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) == 5 && fields[0] == idStr && fields[1] == "" {
			matched = append(matched, fields)
		}
	}
	if len(matched) != 1 {
		return ShareState{}, fmt.Errorf("expected one live sshare row for account association %d (%s); found %d", assocID, account, len(matched))
	}
	return ShareState{
		AssocID:     assocID,
		LimitsField: matched[0][2],
		RawField:    matched[0][3],
		RunField:    matched[0][4],
	}, nil
}

func (e *ExecAdapter) LiveUsage(ctx context.Context, q UsageQuery) ([]UsageRow, error) {
	acctCSV := strings.Join(q.Accounts, ",")
	if acctCSV == "" {
		return nil, fmt.Errorf("Unable to run sshare as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
	}
	tres := q.TRES
	if tres == "" {
		tres = "cpu"
	}

	var args []string
	if tres == "cpu" && !q.ShowCommitted {
		args = []string{"-hp", "-M", q.Cluster}
		if q.User != "" {
			args = append(args, "-u", q.User)
		} else {
			args = append(args, "-a")
		}
		args = append(args, "-A", acctCSV)
	} else {
		args = []string{"-M", q.Cluster}
		if q.User != "" {
			args = append(args, "-u", q.User)
		} else {
			args = append(args, "-a")
		}
		outFields := "Account,User,GrpTRESRaw"
		if tres == "cpu" {
			outFields = "Account,User,RawUsage,TRESRunMins"
		} else if q.ShowCommitted {
			outFields = "Account,User,GrpTRESRaw,TRESRunMins"
		}
		args = append(args, "-A", acctCSV, "-n", "-P", "-o", outFields)
	}

	raw, stderr, err := e.runner.Run(ctx, e.sshare, args...)
	if err != nil {
		return nil, wrapStderrErr("Unable to run sshare", stderr, err)
	}

	var rows []UsageRow
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER:") {
			continue
		}
		parts := strings.Split(line, "|")
		var row UsageRow
		switch {
		case tres == "cpu" && !q.ShowCommitted:
			if len(parts) < 5 || parts[0] == "" {
				continue
			}
			row.Account = strings.ToUpper(parts[0])
			row.User = parts[1]
			if reNumber.MatchString(parts[4]) {
				if f, perr := strconv.ParseFloat(parts[4], 64); perr == nil {
					row.UsedMins = int64(math.Round(f / 60.0)) // sshare RawUsage is in seconds
				}
			}
		case tres == "cpu":
			if len(parts) < 4 || parts[0] == "" {
				continue
			}
			row.Account = strings.ToUpper(parts[0])
			row.User = parts[1]
			if reNumber.MatchString(parts[2]) {
				if f, perr := strconv.ParseFloat(parts[2], 64); perr == nil {
					row.UsedMins = int64(math.Round(f / 60.0))
				}
			}
			valStr, found, eerr := extractTRESValue(parts[3], "cpu")
			if eerr != nil {
				return nil, eerr
			}
			if found {
				row.RunMins = roundFloatStr(valStr)
			}
		default:
			if len(parts) < 3 || parts[0] == "" {
				continue
			}
			row.Account = strings.ToUpper(parts[0])
			row.User = parts[1]
			valStr, found, eerr := extractTRESValue(parts[2], tres)
			if eerr != nil {
				return nil, eerr
			}
			if found {
				row.UsedMins = roundFloatStr(valStr) // GrpTRESRaw is already in minutes
			}
			if q.ShowCommitted && len(parts) >= 4 {
				rStr, rFound, rerr := extractTRESValue(parts[3], tres)
				if rerr != nil {
					return nil, rerr
				}
				if rFound {
					row.RunMins = roundFloatStr(rStr)
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (e *ExecAdapter) HistoricalUsage(ctx context.Context, q HistoryQuery) ([]UsageRow, error) {
	acctCSV := strings.Join(q.Accounts, ",")
	if acctCSV == "" {
		return nil, fmt.Errorf("Unable to run sreport as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
	}
	tres := q.TRES
	if tres == "" {
		tres = "cpu"
	}
	args := []string{"-t", "minutes", "-np"}
	if tres != "cpu" {
		args = append(args, "-T", tres)
	}
	args = append(args,
		"cluster", "AccountUtilizationByUser",
		"start="+q.StartDate,
		"end="+q.EndDate,
		"clusters="+q.Cluster,
		"account="+acctCSV,
	)
	raw, stderr, err := e.runner.Run(ctx, e.sreport, args...)
	if err != nil {
		return nil, wrapStderrErr("Unable to run sreport", stderr, err)
	}

	var rows []UsageRow
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 5 {
			continue
		}
		var used int64
		if tres != "cpu" && len(parts) >= 6 && strings.EqualFold(parts[4], tres) {
			used = roundFloatStr(parts[5])
		} else {
			used = roundFloatStr(parts[4])
		}
		rows = append(rows, UsageRow{
			Account:  strings.ToUpper(parts[1]),
			User:     parts[2],
			UsedMins: used,
		})
	}
	return rows, nil
}

func (e *ExecAdapter) CreateAccount(ctx context.Context, opts CreateAccountOptions) error {
	parent := opts.Parent
	if parent == "" {
		parent = "root"
	}
	args := []string{
		"-i", "add", "account", opts.Account,
		"cluster=" + opts.Cluster, "parent=" + parent, "GrpCPUMins=0",
	}
	args = appendPolicyArgs(args, opts.Policy)
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to create account %s", opts.Account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) ModifyAccount(ctx context.Context, opts ModifyAccountOptions) error {
	setArgs := appendPolicyArgs(nil, opts.Policy)
	if len(setArgs) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	args := []string{"-i", "modify", "account", "where", "account=" + opts.Account, "cluster=" + opts.Cluster, "set"}
	args = append(args, setArgs...)
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to modify account %s", opts.Account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) DeleteAccount(ctx context.Context, cluster, account, parent string) error {
	if parent == "" {
		parent = "root"
	}
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-i", "delete", "account", account,
		"cluster="+cluster, "parent="+parent,
	)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to delete account %s", account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) SetSubmitHold(ctx context.Context, cluster, account string, maxSubmitJobs int) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-i", "modify", "account",
		"where", "account="+account, "cluster="+cluster,
		"set", fmt.Sprintf("MaxSubmitJobs=%d", maxSubmitJobs),
	)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to set MaxSubmitJobs on account %s", account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) ListAccounts(ctx context.Context, cluster string, verbose, pipeFormat bool) ([]ProjectRow, string, error) {
	if !pipeFormat {
		var args []string
		if !verbose {
			args = append(args, "-n")
		}
		args = append(args, "list", "associations", "format=cluster%30,account%30")
		if cluster != "" {
			args = append(args, "cluster="+cluster)
		}
		raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
		if err != nil {
			return nil, "", wrapStderrErr("failed to list accounts", stderr, err)
		}
		seen := make(map[string]bool)
		var lines []string
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" || seen[line] {
				continue
			}
			seen[line] = true
			lines = append(lines, line)
		}
		sort.Strings(lines)
		var b strings.Builder
		for _, line := range lines {
			b.WriteString(line)
			b.WriteByte('\n')
		}
		return nil, b.String(), nil
	}

	args := []string{"-nP", "list", "associations", "format=cluster,account"}
	if cluster != "" {
		args = append(args, "cluster="+cluster)
	}
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return nil, "", wrapStderrErr("failed to list accounts", stderr, err)
	}
	seen := make(map[string]bool)
	rows := []ProjectRow{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			continue
		}
		key := parts[0] + "|" + parts[1]
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, ProjectRow{Cluster: parts[0], Account: parts[1]})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Cluster != rows[j].Cluster {
			return rows[i].Cluster < rows[j].Cluster
		}
		return rows[i].Account < rows[j].Account
	})
	return rows, "", nil
}

func (e *ExecAdapter) AddCoordinator(ctx context.Context, account, username string) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-i", "add", "coordinator",
		"account="+account, "names="+username,
	)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to add coordinator %s to %s", username, account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) DeleteCoordinator(ctx context.Context, account, username string) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-i", "delete", "coordinator",
		"account="+account, "names="+username,
	)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to remove coordinator %s from %s", username, account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) ListCoordinators(ctx context.Context, account string) ([]CoordinatorRow, error) {
	args := []string{"-nP", "list", "accounts", "withcoordinator", "format=Account,Coordinators"}
	if account != "" {
		args = append(args, "names="+account)
	}
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return nil, wrapStderrErr("failed to list coordinators", stderr, err)
	}
	rows := []CoordinatorRow{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || parts[0] == "" {
			continue
		}
		coords := parseCSVItems(parts[1])
		if coords == nil {
			coords = []string{}
		}
		rows = append(rows, CoordinatorRow{Account: parts[0], Coordinators: coords})
	}
	return rows, nil
}

func (e *ExecAdapter) AddProjectUser(ctx context.Context, opts AddProjectUserOptions) error {
	args := []string{
		"-i", "add", "user", opts.Username,
		"account=" + opts.Account, "cluster=" + opts.Cluster,
	}
	args = appendPolicyArgs(args, opts.Policy)
	if _, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...); err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to add user %s to account %s", opts.Username, opts.Account), stderr, err)
	}
	if opts.SetDefault {
		if _, stderr, err := e.runner.Run(ctx, e.sacctmgr,
			"-i", "update", "users",
			"set", "DefaultAccount="+opts.Account,
			"where", "user="+opts.Username, "cluster="+opts.Cluster,
		); err != nil {
			return wrapStderrErr(fmt.Sprintf("failed to set default account for user %s", opts.Username), stderr, err)
		}
	}
	return nil
}

func (e *ExecAdapter) DeleteProjectUser(ctx context.Context, cluster, account, username string) error {
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr,
		"-i", "delete", "user", username,
		"account="+account, "cluster="+cluster,
	)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to remove user %s from account %s", username, account), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) CreateUser(ctx context.Context, opts CreateUserOptions) error {
	args := []string{
		"-i", "add", "user",
		"cluster=" + opts.Cluster, "name=" + opts.Username, "account=" + opts.Account,
	}
	args = appendPolicyArgs(args, opts.Policy)
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to create user %s", opts.Username), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) ModifyUser(ctx context.Context, opts ModifyUserOptions) error {
	setArgs := appendPolicyArgs(nil, opts.Policy)
	if len(setArgs) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	args := []string{"-i", "modify", "user", "where", "name=" + opts.Username, "cluster=" + opts.Cluster}
	if opts.Account != "" {
		args = append(args, "account="+opts.Account)
	}
	args = append(args, "set")
	args = append(args, setArgs...)
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to modify user %s", opts.Username), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) DeleteUser(ctx context.Context, cluster, account, username string) error {
	args := []string{"-i", "delete", "user", "where", "name=" + username, "cluster=" + cluster}
	if account != "" {
		args = append(args, "account="+account)
	}
	_, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return wrapStderrErr(fmt.Sprintf("failed to delete user %s", username), stderr, err)
	}
	return nil
}

func (e *ExecAdapter) ListUsers(ctx context.Context, opts ListUsersOptions) ([]UserRow, string, error) {
	var args []string
	if !opts.PipeFormat {
		if !opts.Verbose {
			args = append(args, "-n")
		}
	} else {
		args = append(args, "-nP")
	}
	args = append(args, "list", "users")
	if opts.Cluster != "" {
		args = append(args, "cluster="+opts.Cluster)
	}
	if opts.Account != "" {
		args = append(args, "DefaultAccount="+opts.Account)
	}
	if opts.Username != "" {
		args = append(args, "names="+opts.Username)
	}
	if !opts.PipeFormat {
		args = append(args, "format=User,DefaultAccount%15,AdminLevel%15")
	} else {
		args = append(args, "format=User,DefaultAccount,AdminLevel")
	}
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return nil, "", wrapStderrErr("failed to list users", stderr, err)
	}
	if !opts.PipeFormat {
		return nil, string(raw), nil
	}

	rows := []UserRow{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) >= 3 {
			rows = append(rows, UserRow{
				User:           strings.TrimSpace(parts[0]),
				DefaultAccount: strings.TrimSpace(parts[1]),
				AdminLevel:     strings.TrimSpace(parts[2]),
			})
		} else if len(parts) == 2 {
			rows = append(rows, UserRow{
				User:           strings.TrimSpace(parts[0]),
				DefaultAccount: strings.TrimSpace(parts[1]),
			})
		}
	}
	return rows, "", nil
}

func (e *ExecAdapter) DefaultAccount(ctx context.Context, cluster, username string) (string, error) {
	args := []string{"-nP", "list", "users"}
	if cluster != "" {
		args = append(args, "withassoc", "cluster="+cluster)
	}
	args = append(args, "names="+username, "format=DefaultAccount%30")
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return "", wrapStderrErr(fmt.Sprintf("failed to query default account for %s", username), stderr, err)
	}
	firstLine := strings.SplitN(string(raw), "\n", 2)[0]
	firstField := strings.SplitN(firstLine, "|", 2)[0]
	return strings.TrimSpace(firstField), nil
}

func (e *ExecAdapter) DefaultAccountVerbose(ctx context.Context, cluster, username string) (string, error) {
	args := []string{"list", "users", "withassoc"}
	if cluster != "" {
		args = append(args, "cluster="+cluster)
	}
	args = append(args, "names="+username, "format=user%30,cluster%30,DefaultAccount%30")
	raw, stderr, err := e.runner.Run(ctx, e.sacctmgr, args...)
	if err != nil {
		return "", wrapStderrErr(fmt.Sprintf("failed to query default account for %s", username), stderr, err)
	}
	return string(raw), nil
}

func sacctClusterArgs(cluster string) []string {
	if cluster != "" {
		return []string{"-M", cluster}
	}
	return nil
}

// JobCPUTime intentionally issues up to two separate sacct calls to preserve
// the t/functional.sh:725,734,741 mock contract.
func (e *ExecAdapter) JobCPUTime(ctx context.Context, cluster, account string, jobID int64) (string, string, error) {
	jobStr := strconv.FormatInt(jobID, 10)
	cArgs := sacctClusterArgs(cluster)

	if account == "" {
		args := append([]string{"-X", "-P", "-n"}, cArgs...)
		args = append(args, "--format", "account", "-j", jobStr)
		raw, stderr, err := e.runner.Run(ctx, e.sacct, args...)
		if err != nil {
			return "", "", wrapStderr(fmt.Sprintf("failed to query sacct for jobid %d", jobID), stderr)
		}
		firstLine := strings.SplitN(string(raw), "\n", 2)[0]
		account = strings.TrimSpace(strings.SplitN(firstLine, "|", 2)[0])
		if account == "" {
			return "", "", fmt.Errorf("unable to determine account for jobid %d", jobID)
		}
	}

	args := append([]string{"-X", "-P", "-n"}, cArgs...)
	args = append(args, "--format", "cputime", "-j", jobStr)
	raw, stderr, err := e.runner.Run(ctx, e.sacct, args...)
	if err != nil {
		return "", "", wrapStderr(fmt.Sprintf("failed to query sacct for jobid %d", jobID), stderr)
	}
	firstLine := strings.SplitN(string(raw), "\n", 2)[0]
	cpuTime := strings.TrimSpace(strings.SplitN(firstLine, "|", 2)[0])
	if cpuTime == "" {
		return "", "", fmt.Errorf("jobid %d not found or has no CPUTime", jobID)
	}
	return account, cpuTime, nil
}

func (e *ExecAdapter) JobTRESElapsed(ctx context.Context, cluster, account string, jobID int64) (string, string, string, error) {
	jobStr := strconv.FormatInt(jobID, 10)
	args := append([]string{"-X", "-P", "-n"}, sacctClusterArgs(cluster)...)
	args = append(args, "--format", "Account,AllocTRES,Elapsed", "-j", jobStr)
	raw, stderr, err := e.runner.Run(ctx, e.sacct, args...)
	if err != nil {
		return "", "", "", wrapStderr(fmt.Sprintf("failed to query sacct for jobid %d", jobID), stderr)
	}
	firstLine := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	parts := strings.Split(firstLine, "|")
	if len(parts) < 3 || firstLine == "" {
		return "", "", "", fmt.Errorf("jobid %d not found or has no accounting record", jobID)
	}
	if account == "" {
		account = strings.TrimSpace(parts[0])
		if account == "" {
			return "", "", "", fmt.Errorf("unable to determine account for jobid %d", jobID)
		}
	}
	return account, parts[1], strings.TrimSpace(parts[2]), nil
}

func (e *ExecAdapter) SubmitBatch(ctx context.Context, scriptPath string) ([]byte, []byte, error) {
	return e.runner.Run(ctx, e.sbatch, scriptPath)
}

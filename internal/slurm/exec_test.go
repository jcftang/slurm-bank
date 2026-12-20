package slurm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type recordedCall struct {
	name string
	args []string
}

type mockRunner struct {
	calls   []recordedCall
	lookErr map[string]error
	fn      func(name string, args []string) (stdout, stderr string, err error)
}

func (m *mockRunner) LookPath(file string) (string, error) {
	if m.lookErr != nil {
		if err, ok := m.lookErr[file]; ok {
			return "", err
		}
	}
	return "/usr/bin/" + file, nil
}

func (m *mockRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	cp := make([]string, len(args))
	copy(cp, args)
	m.calls = append(m.calls, recordedCall{name: name, args: cp})
	out, errOut, err := m.fn(name, args)
	return []byte(out), []byte(errOut), err
}

func (m *mockRunner) lastCall() string {
	if len(m.calls) == 0 {
		return ""
	}
	c := m.calls[len(m.calls)-1]
	return c.name + " " + strings.Join(c.args, " ")
}

func TestExecAdapter_EnvOverrides(t *testing.T) {
	t.Setenv("SACCTMGR_BIN", "/opt/slurm/sacctmgr")
	t.Setenv("SSHARE_BIN", "/opt/slurm/sshare")
	t.Setenv("SCONTROL_BIN", "/opt/slurm/scontrol")
	t.Setenv("SINFO_BIN", "/opt/slurm/sinfo")
	t.Setenv("SREPORT_BIN", "/opt/slurm/sreport")
	t.Setenv("SACCT_BIN", "/opt/slurm/sacct")
	t.Setenv("SBATCH_BIN", "/opt/slurm/sbatch")

	var buf bytes.Buffer
	e := NewExecAdapter(true, &buf)
	if e.sacctmgr != "/opt/slurm/sacctmgr" ||
		e.sshare != "/opt/slurm/sshare" ||
		e.scontrol != "/opt/slurm/scontrol" ||
		e.sinfo != "/opt/slurm/sinfo" ||
		e.sreport != "/opt/slurm/sreport" ||
		e.sacct != "/opt/slurm/sacct" ||
		e.sbatch != "/opt/slurm/sbatch" {
		t.Fatalf("unexpected *_BIN overrides: %+v", e)
	}
}

func TestExecAdapter_AccountRecordAndWOPLimits(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		return "acct|alice||root|10|60|\nacct||gpu|root|11|60|\nacct|||root|42|6000|gres/gpu=1200\n", "", nil
	}}
	e := NewExecAdapterWithRunner(mr)
	rec, err := e.AccountRecord(context.Background(), "c1", "acct")
	if err != nil {
		t.Fatalf("AccountRecord: %v", err)
	}
	wantCmd := "sacctmgr -nP list associations Clusters=c1 Accounts=acct Format=Account,User,Partition,ParentName,ID,GrpCPUMins,GrpTRESMins%1000 WOPLimits"
	if got := mr.lastCall(); got != wantCmd {
		t.Fatalf("cmd = %q, want %q", got, wantCmd)
	}
	if rec.Name != "acct" || rec.ParentName != "root" || rec.AssocID != 42 || rec.CPULimitField != "6000" || rec.TRESLimitsField != "gres/gpu=1200" {
		t.Fatalf("unexpected AccountRecord: %+v", rec)
	}
}

func TestExecAdapter_ClusterConfigAndLocalCluster(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		if len(args) == 2 && args[0] == "show" {
			return "ClusterName = first\nClusterName = realcluster extra\n", "", nil
		}
		return "PriorityType = priority/multifactor\nAccountingStorageTRES = gres/gpu,cpu\nAccountingStorageEnforce = safe,limits\nPriorityType = priority/basic\n", "", nil
	}}
	e := NewExecAdapterWithRunner(mr)

	local, err := e.LocalCluster(context.Background())
	if err != nil || local != "realcluster" {
		t.Fatalf("LocalCluster = %q, err=%v; want realcluster", local, err)
	}
	if got := mr.lastCall(); got != "scontrol show config" {
		t.Fatalf("cmd = %q", got)
	}

	cfg, err := e.ClusterConfig(context.Background(), "c1")
	if err != nil {
		t.Fatalf("ClusterConfig: %v", err)
	}
	if got := mr.lastCall(); got != "scontrol -M c1 show config" {
		t.Fatalf("cmd = %q", got)
	}
	if cfg.PriorityType != "priority/multifactor" {
		t.Fatalf("PriorityType = %q, want first match priority/multifactor", cfg.PriorityType)
	}
	if !cfg.HasTRES("gres/gpu") || !cfg.EnforcesLimits() {
		t.Fatalf("unexpected Config helpers: %+v", cfg)
	}
}

func TestExecAdapter_SinfoArgContractsAndClusterHeaderStripping(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		if args[0] == "-h" {
			return "CLUSTER: remote\n8+ debug\n32 batch\n16+ gpu\n", "", nil
		}
		return "CLUSTER: cluster-a\nCPUS(A/I/O/T)\n0/0/0/16\nCLUSTER: cluster-b\n0/0/0/32\n", "", nil
	}}
	e := NewExecAdapterWithRunner(mr)

	minC, maxC, err := e.NodeCPURange(context.Background(), "remote")
	if err != nil || minC != 8 || maxC != 32 {
		t.Fatalf("NodeCPURange = (%d,%d), err=%v; want (8,32)", minC, maxC, err)
	}
	// Critical: no space between -M and cluster (t/functional.sh:509)
	if got := mr.lastCall(); got != "sinfo -h --format %c %P -Mremote" {
		t.Fatalf("NodeCPURange cmd = %q, want %q", got, "sinfo -h --format %c %P -Mremote")
	}

	rows, err := e.PartitionCores(context.Background(), "all", "gpu")
	if err != nil {
		t.Fatalf("PartitionCores: %v", err)
	}
	// Critical: space between -M and cluster (t/functional.sh:532)
	if got := mr.lastCall(); got != "sinfo -o %C -h -M all -p gpu" {
		t.Fatalf("PartitionCores cmd = %q, want %q", got, "sinfo -o %C -h -M all -p gpu")
	}
	want := []ClusterCores{{Cluster: "cluster-a", Cores: 16}, {Cluster: "cluster-b", Cores: 32}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("PartitionCores = %+v, want %+v", rows, want)
	}
}

func TestExecAdapter_PartitionBillingWeights(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		return "CLUSTER: c1\nPartitionName=gpu Default=YES TRESBillingWeights=CPU=1.0,GRES/gpu=4.0\nPartitionName=cpu Default=NO\n", "", nil
	}}
	e := NewExecAdapterWithRunner(mr)

	rows, err := e.PartitionBillingWeights(context.Background(), "c1", "")
	if err != nil {
		t.Fatalf("PartitionBillingWeights: %v", err)
	}
	if len(rows) != 2 || !rows[0].Default || rows[0].Weights["gres/gpu"] != 4.0 || rows[0].Weights["cpu"] != 1.0 {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	if got := rows[1].Weights; len(got) != 0 {
		t.Fatalf("expected empty weights map for cpu partition, got %+v", got)
	}
}

func TestExecAdapter_LiveShareAndUsageNormalization(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "ID,User,GrpTRESMins"):
			return "CLUSTER: c1\n42|alice|gres/gpu=600|gres/gpu=10|gres/gpu=5\n42||gres/gpu=600|gres/gpu=120|gres/gpu=60\n", "", nil
		case strings.HasPrefix(joined, "-hp "):
			// RawUsage column 5 is in seconds (36000s = 600m)
			return "CLUSTER: c1\nproj-a||x|x|36000|\nproj-a|alice|x|x|7200|\n", "", nil
		case strings.Contains(joined, "RawUsage,TRESRunMins"):
			return "CLUSTER: c1\nproj-a||36000|cpu=1200\n", "", nil
		case strings.Contains(joined, "GrpTRESRaw"):
			// GrpTRESRaw is already in minutes (no /60!)
			return "CLUSTER: c1\nproj-a||gres/gpu=600|gres/gpu=300\n", "", nil
		}
		return "", "", fmt.Errorf("unexpected args: %s", joined)
	}}
	e := NewExecAdapterWithRunner(mr)
	ctx := context.Background()

	st, err := e.LiveShareState(ctx, "c1", "proj-a", 42)
	if err != nil || st.RawField != "gres/gpu=120" || st.RunField != "gres/gpu=60" {
		t.Fatalf("LiveShareState = %+v, err=%v", st, err)
	}

	cpuRows, err := e.LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"proj-a"}, User: "alice", TRES: "cpu"})
	if err != nil || len(cpuRows) != 2 || cpuRows[0].UsedMins != 600 || cpuRows[1].UsedMins != 120 {
		t.Fatalf("LiveUsage CPU = %+v, err=%v", cpuRows, err)
	}
	if !strings.Contains(mr.lastCall(), "-u alice") {
		t.Fatalf("expected -u alice in sshare cmd: %s", mr.lastCall())
	}

	commRows, err := e.LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"proj-a"}, TRES: "cpu", ShowCommitted: true})
	if err != nil || len(commRows) != 1 || commRows[0].UsedMins != 600 || commRows[0].RunMins != 1200 {
		t.Fatalf("LiveUsage CPU committed = %+v, err=%v", commRows, err)
	}
	if !strings.Contains(mr.lastCall(), " -a ") {
		t.Fatalf("expected -a in sshare cmd: %s", mr.lastCall())
	}

	gpuRows, err := e.LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"proj-a"}, TRES: "gres/gpu", ShowCommitted: true})
	if err != nil || len(gpuRows) != 1 || gpuRows[0].UsedMins != 600 || gpuRows[0].RunMins != 300 {
		t.Fatalf("LiveUsage GPU = %+v, err=%v", gpuRows, err)
	}
}

func TestExecAdapter_JobCPUTimeTwoCallsAndJobTRESElapsed(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "--format account"):
			return "refundacct\n", "", nil
		case strings.Contains(joined, "--format cputime"):
			return "04:00:00\n00:30:00\n", "", nil
		case strings.Contains(joined, "--format Account,AllocTRES,Elapsed"):
			return "acct1|billing=20,cpu=8,gres/gpu=2|02:00:00\n", "", nil
		}
		return "", "", fmt.Errorf("unexpected sacct: %s", joined)
	}}
	e := NewExecAdapterWithRunner(mr)
	ctx := context.Background()

	// Two calls when account is empty (t/functional.sh:725,734,741)
	acct, cpuTime, err := e.JobCPUTime(ctx, "remotecluster", "", 456)
	if err != nil || acct != "refundacct" || cpuTime != "04:00:00" {
		t.Fatalf("JobCPUTime = (%q,%q), err=%v", acct, cpuTime, err)
	}
	if len(mr.calls) != 2 {
		t.Fatalf("expected 2 sacct calls, got %d: %+v", len(mr.calls), mr.calls)
	}
	if got := mr.calls[0].name + " " + strings.Join(mr.calls[0].args, " "); got != "sacct -X -P -n -M remotecluster --format account -j 456" {
		t.Fatalf("call 0 = %q", got)
	}
	if got := mr.calls[1].name + " " + strings.Join(mr.calls[1].args, " "); got != "sacct -X -P -n -M remotecluster --format cputime -j 456" {
		t.Fatalf("call 1 = %q", got)
	}

	// Single call when account is supplied
	mr.calls = nil
	acct, cpuTime, err = e.JobCPUTime(ctx, "", "explicit", 123)
	if err != nil || acct != "explicit" || cpuTime != "04:00:00" || len(mr.calls) != 1 {
		t.Fatalf("JobCPUTime explicit = (%q,%q), calls=%d, err=%v", acct, cpuTime, len(mr.calls), err)
	}
	if got := mr.lastCall(); got != "sacct -X -P -n --format cputime -j 123" {
		t.Fatalf("explicit cmd = %q", got)
	}

	// Non-CPU single call
	acct, alloc, elapsed, err := e.JobTRESElapsed(ctx, "c1", "", 987)
	if err != nil || acct != "acct1" || alloc != "billing=20,cpu=8,gres/gpu=2" || elapsed != "02:00:00" {
		t.Fatalf("JobTRESElapsed = (%q,%q,%q), err=%v", acct, alloc, elapsed, err)
	}
}

func TestExecAdapter_StderrPropagationAndRequireBinary(t *testing.T) {
	mr := &mockRunner{
		lookErr: map[string]error{"sshare": errors.New("not found")},
		fn: func(name string, args []string) (string, string, error) {
			return "", "  slurmdbd connection refused  \n", errors.New("exit status 1")
		},
	}
	e := NewExecAdapterWithRunner(mr)
	ctx := context.Background()

	if err := e.SetAccountLimits(ctx, "c1", "acct", []LimitUpdate{{TRES: "cpu", Mins: 120}}); err == nil || !strings.Contains(err.Error(), "slurmdbd connection refused") {
		t.Fatalf("expected stderr in SetAccountLimits error, got: %v", err)
	}
	if _, err := e.LiveShareState(ctx, "c1", "acct", 1); err == nil || !strings.Contains(err.Error(), "sshare is required") {
		t.Fatalf("expected requireBinary error, got: %v", err)
	}
}

func TestExecAdapter_SetAccountLimitsBatchesTRES(t *testing.T) {
	mr := &mockRunner{fn: func(string, []string) (string, string, error) { return "", "", nil }}
	e := NewExecAdapterWithRunner(mr)
	err := e.SetAccountLimits(context.Background(), "c1", "acct1", []LimitUpdate{
		{TRES: "cpu", Mins: 0},
		{TRES: "gres/gpu", Mins: 0},
		{TRES: "billing", Mins: 0},
	})
	if err != nil {
		t.Fatalf("SetAccountLimits: %v", err)
	}
	want := "sacctmgr -i modify account account=acct1 set GrpCPUMins=0 GrpTRESMins=gres/gpu=0,billing=0 where cluster=c1"
	if got := mr.lastCall(); got != want {
		t.Fatalf("cmd = %q, want %q", got, want)
	}
}

func TestFakeSlurm_StateAndFaultInjection(t *testing.T) {
	f := NewFakeSlurm()
	f.LocalClusterName = "c1"
	f.AddAccount("c1", &FakeAccount{
		Name:       "acct1",
		ParentName: "root",
		AssocID:    42,
		CPULimit:   "6000",
		TRESLimits: map[string]string{"gres/gpu": "1200"},
	})

	ctx := context.Background()

	// IgnoreNextModify leaves state untouched
	f.IgnoreNextModify = true
	if err := f.SetAccountLimits(ctx, "c1", "acct1", []LimitUpdate{{TRES: "cpu", Mins: 9000}}); err != nil {
		t.Fatalf("IgnoreNextModify returned err: %v", err)
	}
	if snap, ok := f.GetAccount("c1", "acct1"); !ok || snap.CPULimit != "6000" {
		t.Fatalf("expected untouched CPULimit=6000, got %+v ok=%v", snap, ok)
	}

	// WriteUnsetOnModify clears target limit
	f.WriteUnsetOnModify = true
	if err := f.SetAccountLimits(ctx, "c1", "acct1", []LimitUpdate{{TRES: "gres/gpu", Mins: 1800}}); err != nil {
		t.Fatalf("WriteUnsetOnModify returned err: %v", err)
	}
	if snap, _ := f.GetAccount("c1", "acct1"); snap.TRESLimits["gres/gpu"] != "" {
		t.Fatalf("expected cleared gres/gpu limit, got %+v", snap.TRESLimits)
	}

	// BeforeSecondRead fires exactly on read 2
	fired := 0
	f.BeforeSecondRead = func(cluster, account string) { fired++ }
	_, _ = f.AccountRecord(ctx, "c1", "acct1")
	if fired != 0 {
		t.Fatalf("hook fired too early: %d", fired)
	}
	_, _ = f.AccountRecord(ctx, "c1", "acct1")
	if fired != 1 {
		t.Fatalf("expected hook to fire once on 2nd read, got %d", fired)
	}

	// FailNextModify returns injected error once
	f.FailNextModify = errors.New("boom")
	if err := f.SetAccountLimits(ctx, "c1", "acct1", []LimitUpdate{{TRES: "cpu", Mins: 100}}); err == nil || err.Error() != "boom" {
		t.Fatalf("expected injected boom error, got %v", err)
	}
	if err := f.SetAccountLimits(ctx, "c1", "acct1", []LimitUpdate{{TRES: "cpu", Mins: 100}}); err != nil {
		t.Fatalf("expected second modify to succeed, got %v", err)
	}
	if snap, _ := f.GetAccount("c1", "acct1"); snap.CPULimit != "100" {
		t.Fatalf("expected CPULimit=100, got %s", snap.CPULimit)
	}
}

func TestExecAdapter_ClusterAccountUserAndHistoryContracts(t *testing.T) {
	mr := &mockRunner{fn: func(name string, args []string) (string, string, error) {
		joined := strings.Join(args, " ")
		switch name {
		case "sreport":
			return "c1|proj-a||x|gres/gpu|600|\nc1|proj-a|alice|x|gres/gpu|120|\n", "", nil
		case "sbatch":
			return "Submitted batch job 42\n", "", nil
		case "sacctmgr":
			switch {
			case strings.Contains(joined, "format=cluster%30,account%30"):
				return "c1 acct-b\nc1 acct-a\nc1 acct-b\n", "", nil
			case strings.Contains(joined, "list cluster format=cluster%30"):
				return "c1\nc2\n", "", nil
			case strings.Contains(joined, "Format=Cluster,TRES%1000"):
				return "c1|billing=1,cpu=64,gres/gpu=4\n", "", nil
			case strings.Contains(joined, "format=Account,User,GrpTRESMins%1000"):
				return "proj-a||gres/gpu=600\nproj-a|alice|gres/gpu=120\n", "", nil
			case strings.Contains(joined, "list accounts withassoc"):
				return "proj-a|alice\n", "", nil
			case strings.Contains(joined, "format=cluster,account"):
				return "long-cluster|long-acct\nlong-cluster|long-acct\n", "", nil
			case strings.Contains(joined, "withcoordinator"):
				return "acct-a|pi1,pi2\n", "", nil
			case strings.Contains(joined, "format=User,DefaultAccount,AdminLevel"):
				return "alice||None\nbob|acct-a|Operator\n", "", nil
			case strings.Contains(joined, "format=User,DefaultAccount%15,AdminLevel%15"):
				return "alice acct-a None\n", "", nil
			case strings.Contains(joined, "format=DefaultAccount%30"):
				return "acct-a\n", "", nil
			case strings.Contains(joined, "format=user%30,cluster%30,DefaultAccount%30"):
				return "alice c1 acct-a\n", "", nil
			}
		}
		return "", "", nil
	}}
	e := NewExecAdapterWithRunner(mr)
	ctx := context.Background()

	// Cluster CRUD & TRES
	clusters, err := e.ListClusters(ctx)
	if err != nil || !reflect.DeepEqual(clusters, []string{"c1", "c2"}) {
		t.Fatalf("ListClusters = %v, err=%v", clusters, err)
	}
	if got := mr.lastCall(); got != "sacctmgr -n list cluster format=cluster%30" {
		t.Fatalf("ListClusters cmd = %q", got)
	}
	tres, err := e.ClusterTRES(ctx, "c1")
	if err != nil || tres != "billing=1,cpu=64,gres/gpu=4" {
		t.Fatalf("ClusterTRES = %q, err=%v", tres, err)
	}
	if err := e.CreateCluster(ctx, "c3"); err != nil {
		t.Fatalf("CreateCluster: %v", err)
	}
	if err := e.DeleteCluster(ctx, "c3"); err != nil {
		t.Fatalf("DeleteCluster: %v", err)
	}

	// AccountLimits & AccountUsers
	lims, err := e.AccountLimits(ctx, "c1", "gres/gpu")
	if err != nil || lims["PROJ-A"] != "gres/gpu=600" || len(lims) != 1 {
		t.Fatalf("AccountLimits = %+v, err=%v", lims, err)
	}
	ausers, err := e.AccountUsers(ctx, "c1", "proj-a", "alice")
	if err != nil || len(ausers) != 1 || ausers[0].Account != "PROJ-A" || ausers[0].User != "alice" {
		t.Fatalf("AccountUsers = %+v, err=%v", ausers, err)
	}

	// HistoricalUsage
	hrows, err := e.HistoricalUsage(ctx, HistoryQuery{Cluster: "c1", Accounts: []string{"proj-a"}, StartDate: "2026-01-01", EndDate: "2026-01-31", TRES: "gres/gpu"})
	if err != nil || len(hrows) != 2 || hrows[0].UsedMins != 600 || hrows[1].UsedMins != 120 {
		t.Fatalf("HistoricalUsage = %+v, err=%v", hrows, err)
	}
	if !strings.Contains(mr.lastCall(), "sreport -t minutes -np -T gres/gpu cluster AccountUtilizationByUser") {
		t.Fatalf("HistoricalUsage cmd = %q", mr.lastCall())
	}

	// Project & Coordinator lifecycle
	if err := e.CreateAccount(ctx, CreateAccountOptions{Cluster: "c1", Account: "sub", Parent: "dept", Policy: PolicyFields{Org: "phys", QOS: "normal,high", Fairshare: "10"}}); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if !strings.Contains(mr.lastCall(), "parent=dept GrpCPUMins=0 Organization=phys QOS=normal,high Fairshare=10") {
		t.Fatalf("CreateAccount cmd = %q", mr.lastCall())
	}
	if err := e.ModifyAccount(ctx, ModifyAccountOptions{Cluster: "c1", Account: "sub"}); err == nil {
		t.Fatalf("expected empty ModifyAccount error")
	}
	if err := e.ModifyAccount(ctx, ModifyAccountOptions{Cluster: "c1", Account: "sub", Policy: PolicyFields{MaxJobs: "5", MaxSubmitJobs: "10", GrpTRES: "cpu=4"}}); err != nil {
		t.Fatalf("ModifyAccount: %v", err)
	}
	if err := e.SetSubmitHold(ctx, "c1", "sub", 0); err != nil {
		t.Fatalf("SetSubmitHold: %v", err)
	}
	if err := e.DeleteAccount(ctx, "c1", "sub", ""); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	_, rawText, err := e.ListAccounts(ctx, "c1", false, false)
	if err != nil || rawText != "c1 acct-a\nc1 acct-b\n" {
		t.Fatalf("ListAccounts text = %q, err=%v", rawText, err)
	}
	prows, _, err := e.ListAccounts(ctx, "c1", false, true)
	if err != nil || len(prows) != 1 || prows[0].Account != "long-acct" {
		t.Fatalf("ListAccounts pipe = %+v, err=%v", prows, err)
	}
	if err := e.AddCoordinator(ctx, "acct-a", "pi1"); err != nil {
		t.Fatalf("AddCoordinator: %v", err)
	}
	if err := e.DeleteCoordinator(ctx, "acct-a", "pi2"); err != nil {
		t.Fatalf("DeleteCoordinator: %v", err)
	}
	crows, err := e.ListCoordinators(ctx, "acct-a")
	if err != nil || len(crows) != 1 || len(crows[0].Coordinators) != 2 {
		t.Fatalf("ListCoordinators = %+v, err=%v", crows, err)
	}
	if err := e.AddProjectUser(ctx, AddProjectUserOptions{Cluster: "c1", Account: "acct-a", Username: "alice", SetDefault: true, Policy: PolicyFields{Partition: "gpu"}}); err != nil {
		t.Fatalf("AddProjectUser: %v", err)
	}
	if !strings.Contains(mr.lastCall(), "update users set DefaultAccount=acct-a") {
		t.Fatalf("AddProjectUser default cmd = %q", mr.lastCall())
	}
	if err := e.DeleteProjectUser(ctx, "c1", "acct-a", "alice"); err != nil {
		t.Fatalf("DeleteProjectUser: %v", err)
	}

	// User lifecycle
	if err := e.CreateUser(ctx, CreateUserOptions{Cluster: "c1", Account: "acct-a", Username: "alice", Policy: PolicyFields{AdminLevel: "Operator", DefaultAccount: "acct-a"}}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := e.ModifyUser(ctx, ModifyUserOptions{Cluster: "c1", Username: "alice"}); err == nil {
		t.Fatalf("expected empty ModifyUser error")
	}
	if err := e.ModifyUser(ctx, ModifyUserOptions{Cluster: "c1", Account: "acct-a", Username: "alice", Policy: PolicyFields{DefaultQOS: "normal", MaxTRESMins: "cpu=60"}}); err != nil {
		t.Fatalf("ModifyUser: %v", err)
	}
	if err := e.DeleteUser(ctx, "c1", "acct-a", "alice"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	urows, _, err := e.ListUsers(ctx, ListUsersOptions{Cluster: "c1", Account: "acct-a", Username: "alice", PipeFormat: true})
	if err != nil || len(urows) != 2 || urows[0].DefaultAccount != "" || urows[0].AdminLevel != "None" {
		t.Fatalf("ListUsers pipe = %+v, err=%v", urows, err)
	}
	_, utext, err := e.ListUsers(ctx, ListUsersOptions{Cluster: "c1", Verbose: true})
	if err != nil || !strings.Contains(utext, "alice acct-a None") {
		t.Fatalf("ListUsers text = %q, err=%v", utext, err)
	}
	def, err := e.DefaultAccount(ctx, "c1", "alice")
	if err != nil || def != "acct-a" {
		t.Fatalf("DefaultAccount = %q, err=%v", def, err)
	}
	if got := mr.lastCall(); got != "sacctmgr -nP list users withassoc cluster=c1 names=alice format=DefaultAccount%30" {
		t.Fatalf("DefaultAccount cmd = %q", got)
	}
	defV, err := e.DefaultAccountVerbose(ctx, "c1", "alice")
	if err != nil || !strings.Contains(defV, "alice c1 acct-a") {
		t.Fatalf("DefaultAccountVerbose = %q, err=%v", defV, err)
	}

	// SubmitBatch
	out, _, err := e.SubmitBatch(ctx, "job.sh")
	if err != nil || !strings.Contains(string(out), "42") {
		t.Fatalf("SubmitBatch = %q, err=%v", string(out), err)
	}

	// Duplicate TRES rejection in LiveUsage
	mrDup := &mockRunner{fn: func(string, []string) (string, string, error) {
		return "proj-a||gres/gpu=1,gres/gpu=2\n", "", nil
	}}
	if _, err := NewExecAdapterWithRunner(mrDup).LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"proj-a"}, TRES: "gres/gpu"}); err == nil || !strings.Contains(err.Error(), "duplicate gres/gpu") {
		t.Fatalf("expected duplicate TRES error, got %v", err)
	}

	// WithDebug returns a copy without mutating original
	var logBuf bytes.Buffer
	real := NewExecAdapter(false, nil)
	dbg := real.WithDebug(true, &logBuf)
	if dbg == real || real.runner.(*ExecRunner).Debug || !dbg.runner.(*ExecRunner).Debug {
		t.Fatalf("WithDebug did not produce isolated debug copy")
	}
}

func TestExecRunner_LookPathAndRun(t *testing.T) {
	var logBuf bytes.Buffer
	r := &ExecRunner{Debug: true, LogOut: &logBuf}

	if _, err := r.LookPath("sh"); err != nil {
		t.Fatalf("LookPath(sh) failed: %v", err)
	}
	stdout, stderr, err := r.Run(context.Background(), "sh", "-c", "echo out; echo err >&2")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if string(stdout) != "out\n" || string(stderr) != "err\n" {
		t.Fatalf("unexpected stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(logBuf.String(), "DEBUG: exec sh -c") {
		t.Fatalf("expected debug log, got %q", logBuf.String())
	}

	_, stderr, err = r.Run(context.Background(), "sh", "-c", "echo boom >&2; exit 3")
	if err == nil || strings.TrimSpace(string(stderr)) != "boom" {
		t.Fatalf("expected exit error with stderr=boom, got err=%v stderr=%q", err, stderr)
	}
}

func TestExecAdapter_WrapStderrAndErrorPaths(t *testing.T) {
	e := NewExecAdapterWithRunner(&mockRunner{fn: func(name string, args []string) (string, string, error) {
		return "", "backend failed\n", errors.New("exit 1")
	}})
	ctx := context.Background()

	if _, err := e.LocalCluster(ctx); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("LocalCluster err = %v", err)
	}
	if _, err := e.ClusterConfig(ctx, "c1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ClusterConfig err = %v", err)
	}
	if _, err := e.ListClusters(ctx); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ListClusters err = %v", err)
	}
	if _, err := e.ClusterTRES(ctx, "c1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ClusterTRES err = %v", err)
	}
	if err := e.CreateCluster(ctx, "c1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("CreateCluster err = %v", err)
	}
	if err := e.DeleteCluster(ctx, "c1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DeleteCluster err = %v", err)
	}
	if _, _, err := e.NodeCPURange(ctx, "c1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("NodeCPURange err = %v", err)
	}
	if _, err := e.PartitionCores(ctx, "c1", ""); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("PartitionCores err = %v", err)
	}
	if _, err := e.PartitionBillingWeights(ctx, "c1", ""); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("PartitionBillingWeights err = %v", err)
	}
	if _, err := e.AccountRecord(ctx, "c1", "a1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("AccountRecord err = %v", err)
	}
	if _, err := e.AccountLimits(ctx, "c1", "cpu"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("AccountLimits err = %v", err)
	}
	if _, err := e.AccountUsers(ctx, "c1", "a1", ""); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("AccountUsers err = %v", err)
	}
	if _, err := e.LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"a1"}}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("LiveUsage err = %v", err)
	}
	if _, err := e.HistoricalUsage(ctx, HistoryQuery{Cluster: "c1", Accounts: []string{"a1"}}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("HistoricalUsage err = %v", err)
	}
	if err := e.CreateAccount(ctx, CreateAccountOptions{Cluster: "c1", Account: "a1"}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("CreateAccount err = %v", err)
	}
	if err := e.ModifyAccount(ctx, ModifyAccountOptions{Cluster: "c1", Account: "a1", Policy: PolicyFields{Org: "x"}}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ModifyAccount err = %v", err)
	}
	if err := e.DeleteAccount(ctx, "c1", "a1", ""); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DeleteAccount err = %v", err)
	}
	if err := e.SetSubmitHold(ctx, "c1", "a1", 0); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("SetSubmitHold err = %v", err)
	}
	if _, _, err := e.ListAccounts(ctx, "c1", false, false); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ListAccounts text err = %v", err)
	}
	if _, _, err := e.ListAccounts(ctx, "c1", false, true); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ListAccounts pipe err = %v", err)
	}
	if err := e.AddCoordinator(ctx, "a1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("AddCoordinator err = %v", err)
	}
	if err := e.DeleteCoordinator(ctx, "a1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DeleteCoordinator err = %v", err)
	}
	if _, err := e.ListCoordinators(ctx, "a1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ListCoordinators err = %v", err)
	}
	if err := e.AddProjectUser(ctx, AddProjectUserOptions{Cluster: "c1", Account: "a1", Username: "u1"}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("AddProjectUser err = %v", err)
	}
	if err := e.DeleteProjectUser(ctx, "c1", "a1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DeleteProjectUser err = %v", err)
	}
	if err := e.CreateUser(ctx, CreateUserOptions{Cluster: "c1", Account: "a1", Username: "u1"}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("CreateUser err = %v", err)
	}
	if err := e.ModifyUser(ctx, ModifyUserOptions{Cluster: "c1", Username: "u1", Policy: PolicyFields{DefaultAccount: "a1"}}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ModifyUser err = %v", err)
	}
	if err := e.DeleteUser(ctx, "c1", "a1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DeleteUser err = %v", err)
	}
	if _, _, err := e.ListUsers(ctx, ListUsersOptions{Cluster: "c1"}); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("ListUsers err = %v", err)
	}
	if _, err := e.DefaultAccount(ctx, "c1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DefaultAccount err = %v", err)
	}
	if _, err := e.DefaultAccountVerbose(ctx, "c1", "u1"); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("DefaultAccountVerbose err = %v", err)
	}
	if _, _, err := e.JobCPUTime(ctx, "c1", "", 1); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("JobCPUTime err = %v", err)
	}
	if _, _, err := e.JobCPUTime(ctx, "c1", "a1", 1); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("JobCPUTime explicit err = %v", err)
	}
	if _, _, _, err := e.JobTRESElapsed(ctx, "c1", "", 1); err == nil || !strings.Contains(err.Error(), "backend failed") {
		t.Fatalf("JobTRESElapsed err = %v", err)
	}

	// Empty-stderr branch of wrapStderrErr
	eNoErr := NewExecAdapterWithRunner(&mockRunner{fn: func(name string, args []string) (string, string, error) {
		return "", "", errors.New("exit 2")
	}})
	if _, err := eNoErr.ListClusters(ctx); err == nil || !strings.Contains(err.Error(), "exit 2") {
		t.Fatalf("expected wrapped base err without stderr, got %v", err)
	}
}

func TestFakeSlurm_FullLifecycle(t *testing.T) {
	f := NewFakeSlurm()
	ctx := context.Background()

	// Clusters & config
	f.LocalClusterName = "c1"
	f.Configs["c1"] = Config{ClusterName: "c1", PriorityType: "priority/multifactor", AccountingStorageTRES: []string{"cpu", "gres/gpu"}, AccountingStorageEnforce: []string{"safe"}}
	if c, err := f.LocalCluster(ctx); err != nil || c != "c1" {
		t.Fatalf("LocalCluster = %q, %v", c, err)
	}
	if cfg, err := f.ClusterConfig(ctx, "c1"); err != nil || !cfg.HasTRES("gres/gpu") || !cfg.EnforcesLimits() {
		t.Fatalf("ClusterConfig = %+v, %v", cfg, err)
	}
	if err := f.CreateCluster(ctx, "c2"); err != nil {
		t.Fatalf("CreateCluster: %v", err)
	}
	if tres, err := f.ClusterTRES(ctx, "c2"); err != nil || tres == "" {
		t.Fatalf("ClusterTRES: %q, %v", tres, err)
	}
	if list, err := f.ListClusters(ctx); err != nil || len(list) != 1 || list[0] != "c2" {
		t.Fatalf("ListClusters: %v, %v", list, err)
	}
	if err := f.DeleteCluster(ctx, "c2"); err != nil {
		t.Fatalf("DeleteCluster: %v", err)
	}

	// NodeCPURange, PartitionCores, PartitionBillingWeights
	f.NodeCPUs["c1"] = []int64{16, 64, 8}
	if minC, maxC, err := f.NodeCPURange(ctx, "c1"); err != nil || minC != 8 || maxC != 64 {
		t.Fatalf("NodeCPURange = (%d,%d), %v", minC, maxC, err)
	}
	f.Cores["c1"] = []ClusterCores{{Cluster: "c1", Cores: 128}}
	if cores, err := f.PartitionCores(ctx, "c1", ""); err != nil || len(cores) != 1 || cores[0].Cores != 128 {
		t.Fatalf("PartitionCores = %+v, %v", cores, err)
	}
	f.Billing["c1"] = []BillingWeight{{Cluster: "c1", Partition: "gpu", Default: true, Spec: "CPU=1.0,GRES/gpu=4.0"}}
	if bw, err := f.PartitionBillingWeights(ctx, "c1", "gpu"); err != nil || len(bw) != 1 || bw[0].Weights["gres/gpu"] != 4.0 {
		t.Fatalf("PartitionBillingWeights = %+v, %v", bw, err)
	}

	// Accounts, limits, usage, coordinators
	if err := f.CreateAccount(ctx, CreateAccountOptions{Cluster: "c1", Account: "proj1"}); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if err := f.ModifyAccount(ctx, ModifyAccountOptions{Cluster: "c1", Account: "proj1", Policy: PolicyFields{Org: "astro"}}); err != nil {
		t.Fatalf("ModifyAccount: %v", err)
	}
	if err := f.SetSubmitHold(ctx, "c1", "proj1", 0); err != nil {
		t.Fatalf("SetSubmitHold: %v", err)
	}
	if err := f.AddProjectUser(ctx, AddProjectUserOptions{Cluster: "c1", Account: "proj1", Username: "alice", SetDefault: true}); err != nil {
		t.Fatalf("AddProjectUser: %v", err)
	}
	if aus, err := f.AccountUsers(ctx, "c1", "proj1", "alice"); err != nil || len(aus) != 1 {
		t.Fatalf("AccountUsers = %+v, %v", aus, err)
	}
	if lims, err := f.AccountLimits(ctx, "c1", "cpu"); err != nil || lims["PROJ1"] != "0" {
		t.Fatalf("AccountLimits = %+v, %v", lims, err)
	}
	if prows, _, err := f.ListAccounts(ctx, "c1", false, true); err != nil || len(prows) != 1 {
		t.Fatalf("ListAccounts pipe = %+v, %v", prows, err)
	}
	if _, raw, err := f.ListAccounts(ctx, "c1", false, false); err != nil || !strings.Contains(raw, "proj1") {
		t.Fatalf("ListAccounts text = %q, %v", raw, err)
	}
	if err := f.AddCoordinator(ctx, "proj1", "pi1"); err != nil {
		t.Fatalf("AddCoordinator: %v", err)
	}
	if crows, err := f.ListCoordinators(ctx, "proj1"); err != nil || len(crows) != 1 || crows[0].Coordinators[0] != "pi1" {
		t.Fatalf("ListCoordinators = %+v, %v", crows, err)
	}
	if err := f.DeleteCoordinator(ctx, "proj1", "pi1"); err != nil {
		t.Fatalf("DeleteCoordinator: %v", err)
	}

	// Share & usage
	f.Accounts["c1"]["proj1"].TRESRawMins["gres/gpu"] = 120
	f.Accounts["c1"]["proj1"].TRESRunMins["gres/gpu"] = 60
	if st, err := f.LiveShareState(ctx, "c1", "proj1", 1); err != nil || !strings.Contains(st.RawField, "gres/gpu=120") {
		t.Fatalf("LiveShareState = %+v, %v", st, err)
	}
	if urows, err := f.LiveUsage(ctx, UsageQuery{Cluster: "c1", Accounts: []string{"proj1"}, TRES: "gres/gpu", User: "alice"}); err != nil || len(urows) < 1 {
		t.Fatalf("LiveUsage = %+v, %v", urows, err)
	}
	f.History["c1"] = []UsageRow{{Account: "PROJ1", UsedMins: 300}}
	if hrows, err := f.HistoricalUsage(ctx, HistoryQuery{Cluster: "c1", Accounts: []string{"proj1"}}); err != nil || len(hrows) != 1 {
		t.Fatalf("HistoricalUsage = %+v, %v", hrows, err)
	}

	// Users
	if err := f.CreateUser(ctx, CreateUserOptions{Cluster: "c1", Account: "proj1", Username: "bob", Policy: PolicyFields{AdminLevel: "Operator"}}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := f.ModifyUser(ctx, ModifyUserOptions{Cluster: "c1", Username: "bob", Policy: PolicyFields{DefaultAccount: "proj1"}}); err != nil {
		t.Fatalf("ModifyUser: %v", err)
	}
	if urows, _, err := f.ListUsers(ctx, ListUsersOptions{Cluster: "c1", PipeFormat: true}); err != nil || len(urows) != 1 {
		t.Fatalf("ListUsers pipe = %+v, %v", urows, err)
	}
	if _, raw, err := f.ListUsers(ctx, ListUsersOptions{Cluster: "c1"}); err != nil || !strings.Contains(raw, "bob") {
		t.Fatalf("ListUsers text = %q, %v", raw, err)
	}
	if def, err := f.DefaultAccount(ctx, "c1", "bob"); err != nil || def != "proj1" {
		t.Fatalf("DefaultAccount = %q, %v", def, err)
	}
	if defV, err := f.DefaultAccountVerbose(ctx, "c1", "bob"); err != nil || !strings.Contains(defV, "proj1") {
		t.Fatalf("DefaultAccountVerbose = %q, %v", defV, err)
	}
	if err := f.DeleteProjectUser(ctx, "c1", "proj1", "alice"); err != nil {
		t.Fatalf("DeleteProjectUser: %v", err)
	}
	if err := f.DeleteUser(ctx, "c1", "proj1", "bob"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if err := f.DeleteAccount(ctx, "c1", "proj1", "root"); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}

	// Jobs & SubmitBatch
	f.Jobs["c1"] = map[int64]FakeJob{42: {Account: "proj1", CPUTime: "01:00:00", AllocTRES: "gres/gpu=2", Elapsed: "02:00:00"}}
	if a, ct, err := f.JobCPUTime(ctx, "c1", "", 42); err != nil || a != "proj1" || ct != "01:00:00" {
		t.Fatalf("JobCPUTime = (%q,%q), %v", a, ct, err)
	}
	if a, tr, el, err := f.JobTRESElapsed(ctx, "c1", "", 42); err != nil || a != "proj1" || tr != "gres/gpu=2" || el != "02:00:00" {
		t.Fatalf("JobTRESElapsed = (%q,%q,%q), %v", a, tr, el, err)
	}
	if out, _, err := f.SubmitBatch(ctx, "job.sh"); err != nil || !strings.Contains(string(out), "4242") {
		t.Fatalf("SubmitBatch = %q, %v", string(out), err)
	}

	// BeforeRead hook
	hookCalls := 0
	f.BeforeRead = func(op, cluster, account string, count int) { hookCalls++ }
	f.AddAccount("c1", &FakeAccount{Name: "hacct", AssocID: 99, CPULimit: "60"})
	if _, err := f.AccountRecord(ctx, "c1", "hacct"); err != nil || hookCalls != 1 {
		t.Fatalf("BeforeRead hook failed: calls=%d err=%v", hookCalls, err)
	}
}

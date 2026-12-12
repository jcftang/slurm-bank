package bank

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

func TestTransferAtomicAndRollback(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	limits := map[string]int64{"acct-a": 6000, "acct-b": 1200}
	failDepositToB := false

	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				if name != "sacctmgr" {
					return "", fmt.Errorf("unexpected cmd: %s %s", name, joined)
				}
				if strings.Contains(joined, "list associations") {
					var acct string
					for _, a := range args {
						if strings.HasPrefix(a, "Accounts=") {
							acct = strings.TrimPrefix(a, "Accounts=")
						}
					}
					v, ok := limits[acct]
					if !ok {
						return "", nil
					}
					return fmt.Sprintf("%s|||root|42|%d|\n", acct, v), nil
				}
				if strings.Contains(joined, "modify account") {
					var acct string
					var val int64
					for _, a := range args {
						if strings.HasPrefix(a, "account=") {
							acct = strings.TrimPrefix(a, "account=")
						}
						if strings.HasPrefix(a, "GrpCPUMins=") {
							fmt.Sscanf(strings.TrimPrefix(a, "GrpCPUMins="), "%d", &val)
						}
					}
					if failDepositToB && acct == "acct-b" {
						return "", fmt.Errorf("simulated slurmdbd failure")
					}
					limits[acct] = val
					return "", nil
				}
				return "", fmt.Errorf("unexpected sacctmgr: %s", joined)
			}},
			Sacctmgr: "sacctmgr",
		},
	}

	ctx := context.Background()

	// Reject self-transfer
	if err := svc.Transfer(ctx, "c1", "acct-a", "ACCT-A", "5", "cpu", "self"); err == nil {
		t.Fatalf("expected self-transfer to fail")
	}

	// Happy path: transfer 20 hours (1200 mins) from acct-a to acct-b
	if err := svc.Transfer(ctx, "c1", "acct-a", "acct-b", "20", "cpu", "Q2 rebalance"); err != nil {
		t.Fatalf("transfer failed: %v", err)
	}
	if limits["acct-a"] != 4800 || limits["acct-b"] != 2400 {
		t.Fatalf("unexpected limits after transfer: %+v", limits)
	}

	// Rollback path: destination credit fails -> source must be restored
	failDepositToB = true
	if err := svc.Transfer(ctx, "c1", "acct-a", "acct-b", "10", "cpu", "should rollback"); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("expected rollback error, got: %v", err)
	}
	if limits["acct-a"] != 4800 || limits["acct-b"] != 2400 {
		t.Fatalf("limits not restored after rollback: %+v", limits)
	}

	// Verify audit entries via QueryAudit
	entries, err := QueryAudit(AuditFilter{Cluster: "c1"})
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 audit entries (transfer_out, transfer_in, transfer_out, transfer_rollback), got %d", len(entries))
	}
	if entries[0].Op != "transfer_out" || entries[1].Op != "transfer_in" || entries[3].Op != "transfer_rollback" {
		t.Fatalf("unexpected audit ops: %+v", entries)
	}
}

func TestAuditQueryAndFormats(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	seed := []AuditEntry{
		{Timestamp: "2026-01-10T10:00:00Z", Op: "deposit", Actor: "admin", Host: "h1", Cluster: "c1", Account: "proj1", TRES: "cpu", DeltaHours: 100, BeforeMins: 0, AfterMins: 6000, Reason: "grant"},
		{Timestamp: "2026-02-15T12:00:00Z", Op: "deduct", Actor: "admin", Host: "h1", Cluster: "c1", Account: "proj1", TRES: "gres/gpu:a100", DeltaHours: -5, BeforeMins: 600, AfterMins: 300, Reason: "trim"},
		{Timestamp: "2026-03-20T15:00:00Z", Op: "refund", Actor: "ops", Host: "h1", Cluster: "c2", Account: "proj2", TRES: "billing", DeltaHours: 10, BeforeMins: 0, AfterMins: 600, JobID: 555, Reason: "node fail"},
	}
	for _, e := range seed {
		if err := recordAudit(e); err != nil {
			t.Fatalf("recordAudit: %v", err)
		}
	}

	got, err := QueryAudit(AuditFilter{Cluster: "c1", StartDate: "2026-02-01", EndDate: "2026-02-28"})
	if err != nil || len(got) != 1 || got[0].Op != "deduct" {
		t.Fatalf("filtered QueryAudit = %+v, err=%v", got, err)
	}

	limited, err := QueryAudit(AuditFilter{Limit: 2})
	if err != nil || len(limited) != 2 || limited[0].Op != "deduct" || limited[1].Op != "refund" {
		t.Fatalf("limited QueryAudit = %+v, err=%v", limited, err)
	}

	var buf bytes.Buffer
	if err := FormatAudit(limited, "json", &buf); err != nil {
		t.Fatalf("FormatAudit json: %v", err)
	}
	var decoded []AuditEntry
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || len(decoded) != 2 {
		t.Fatalf("invalid audit JSON: %v\n%s", err, buf.String())
	}

	buf.Reset()
	if err := FormatAudit(limited, "csv", &buf); err != nil {
		t.Fatalf("FormatAudit csv: %v", err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(recs) != 3 || recs[0][0] != "ts" {
		t.Fatalf("invalid audit CSV: err=%v recs=%v", err, recs)
	}

	buf.Reset()
	if err := FormatAudit(limited, "text", &buf); err != nil {
		t.Fatalf("FormatAudit text: %v", err)
	}
	if !strings.Contains(buf.String(), "job=555 node fail") {
		t.Fatalf("missing job reason in audit text:\n%s", buf.String())
	}
}

func TestProjectHierarchyModifySuspendResumeAndCoordinators(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	var cmds []string
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				cmds = append(cmds, name+" "+joined)
				if strings.Contains(joined, "list associations") {
					return "subproj|||dept-a|42|6000|\n", nil
				}
				if strings.Contains(joined, "withcoordinator") {
					return "subproj|pi1,pi2\n", nil
				}
				return "", nil
			}},
			Sacctmgr: "sacctmgr",
		},
	}

	ctx := context.Background()

	// Reject leading-dash identifiers on admin commands
	if err := svc.ProjectCreate(ctx, "c1", "-evil"); err == nil {
		t.Fatalf("expected leading-dash account to be rejected")
	}
	if err := svc.ClusterCreate(ctx, "-badcluster"); err == nil {
		t.Fatalf("expected leading-dash cluster to be rejected")
	}

	// Create sub-account with metadata/policy
	if err := svc.ProjectCreateWithOptions(ctx, ProjectCreateOptions{
		Cluster:     "c1",
		Account:     "subproj",
		Parent:      "dept-a",
		Org:         "physics",
		Description: "High Energy",
		QOS:         "normal,high",
		DefaultQOS:  "normal",
		Fairshare:   "50",
	}); err != nil {
		t.Fatalf("ProjectCreateWithOptions: %v", err)
	}
	last := cmds[len(cmds)-1]
	for _, want := range []string{"parent=dept-a", "Organization=physics", "Description=High Energy", "QOS=normal,high", "DefaultQOS=normal", "Fairshare=50"} {
		if !strings.Contains(last, want) {
			t.Fatalf("missing %q in %q", want, last)
		}
	}

	// Modify project
	if err := svc.ProjectModify(ctx, ProjectModifyOptions{
		Cluster: "c1", Account: "subproj", MaxJobs: "100", MaxSubmitJobs: "200", GrpTRES: "cpu=64,gres/gpu=4",
	}); err != nil {
		t.Fatalf("ProjectModify: %v", err)
	}
	last = cmds[len(cmds)-1]
	if !strings.Contains(last, "MaxJobs=100") || !strings.Contains(last, "GrpTRES=cpu=64,gres/gpu=4") {
		t.Fatalf("unexpected modify cmd: %s", last)
	}

	// Suspend & Resume
	if err := svc.ProjectSuspend(ctx, "c1", "subproj", "budget review"); err != nil {
		t.Fatalf("ProjectSuspend: %v", err)
	}
	if !strings.Contains(cmds[len(cmds)-1], "MaxSubmitJobs=0") {
		t.Fatalf("expected MaxSubmitJobs=0, got %s", cmds[len(cmds)-1])
	}
	if err := svc.ProjectResume(ctx, "c1", "subproj", "approved"); err != nil {
		t.Fatalf("ProjectResume: %v", err)
	}
	if !strings.Contains(cmds[len(cmds)-1], "MaxSubmitJobs=-1") {
		t.Fatalf("expected MaxSubmitJobs=-1, got %s", cmds[len(cmds)-1])
	}

	// Coordinators
	if err := svc.ProjectCoordinatorAdd(ctx, "subproj", "pi1"); err != nil {
		t.Fatalf("ProjectCoordinatorAdd: %v", err)
	}
	if err := svc.ProjectCoordinatorDel(ctx, "subproj", "pi2"); err != nil {
		t.Fatalf("ProjectCoordinatorDel: %v", err)
	}
	var buf bytes.Buffer
	if err := svc.ProjectCoordinatorList(ctx, "subproj", "json", &buf); err != nil {
		t.Fatalf("ProjectCoordinatorList: %v", err)
	}
	var coords []CoordinatorRow
	if err := json.Unmarshal(buf.Bytes(), &coords); err != nil || len(coords) != 1 || len(coords[0].Coordinators) != 2 {
		t.Fatalf("unexpected coordinator JSON: %v %s", err, buf.String())
	}
}

func TestUserCRUDAndPipeFormattedLists(t *testing.T) {
	var cmds []string
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				cmds = append(cmds, name+" "+joined)
				if strings.Contains(joined, "list associations") {
					return "very-long-cluster-name-exceeding-30-chars|very-long-account-name-exceeding-30-chars\n", nil
				}
				if strings.Contains(joined, "list users") {
					return "alice||None\nbob|very-long-default-account-name|Operator\n", nil
				}
				return "", nil
			}},
			Sacctmgr: "sacctmgr",
		},
	}

	ctx := context.Background()
	if err := svc.UserCreateWithOptions(ctx, UserCreateOptions{
		Cluster: "c1", Account: "proj1", Username: "alice", AdminLevel: "Operator", Fairshare: "10",
	}); err != nil {
		t.Fatalf("UserCreateWithOptions: %v", err)
	}
	if err := svc.UserModify(ctx, UserModifyOptions{
		Cluster: "c1", Account: "proj1", Username: "alice", DefaultAccount: "proj2", MaxTRESMins: "cpu=6000",
	}); err != nil {
		t.Fatalf("UserModify: %v", err)
	}
	if err := svc.UserDelete(ctx, "c1", "proj1", "alice"); err != nil {
		t.Fatalf("UserDelete: %v", err)
	}

	// Pipe-delimited JSON lists preserve long names and empty DefaultAccount
	var buf bytes.Buffer
	if err := svc.ProjectListFormatted(ctx, "c1", false, "json", &buf); err != nil {
		t.Fatalf("ProjectListFormatted json: %v", err)
	}
	if !strings.Contains(buf.String(), "very-long-account-name-exceeding-30-chars") {
		t.Fatalf("long account name truncated:\n%s", buf.String())
	}

	buf.Reset()
	if err := svc.UserListFormatted(ctx, "c1", "", "", false, "json", &buf); err != nil {
		t.Fatalf("UserListFormatted json: %v", err)
	}
	var users []struct {
		User           string `json:"user"`
		DefaultAccount string `json:"default_account"`
		AdminLevel     string `json:"admin_level"`
	}
	if err := json.Unmarshal(buf.Bytes(), &users); err != nil || len(users) != 2 {
		t.Fatalf("unexpected users JSON: %v\n%s", err, buf.String())
	}
	if users[0].DefaultAccount != "" || users[0].AdminLevel != "None" {
		t.Fatalf("empty DefaultAccount shifted columns: %+v", users[0])
	}
}

func TestBalanceCommittedEndDateAndClusterDefaultAccount(t *testing.T) {
	var seenUserDefaultCluster string
	var seenSreportArgs string

	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacctmgr":
					if strings.Contains(joined, "format=DefaultAccount%30") {
						seenUserDefaultCluster = joined
						return "proj1\n", nil
					}
					if strings.Contains(joined, "list association") {
						return "proj1||6000|\n", nil
					}
					if strings.Contains(joined, "list accounts withassoc") {
						return "proj1|alice|\n", nil
					}
				case "sshare":
					if strings.Contains(joined, "TRESRunMins") {
						// RawUsage=36000s (600m = 10h), TRESRunMins cpu=1200m (20h)
						return "proj1||36000|cpu=1200\nproj1|alice|36000|cpu=1200\n", nil
					}
					return "proj1||x|x|36000|\n", nil
				case "sreport":
					seenSreportArgs = joined
					return "c1|proj1||x|600|\nc1|proj1|alice|x|600|\n", nil
				}
				return "", fmt.Errorf("unexpected: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Sreport:  "sreport",
		},
	}

	ctx := context.Background()

	// --committed in JSON shows Running=20 and EffectiveAvailable=70 (100 - 10 - 20)
	var buf bytes.Buffer
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj1", User: "alice", ShowCommitted: true, Format: "json",
	}, &buf); err != nil {
		t.Fatalf("BalanceStatement --committed: %v", err)
	}
	var report BalanceReportJSON
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal committed JSON: %v", err)
	}
	if len(report.Accounts) != 1 || report.Accounts[0].Running == nil || *report.Accounts[0].Running != 20 || *report.Accounts[0].EffectiveAvailable != 70 {
		t.Fatalf("unexpected committed report: %+v", report.Accounts)
	}

	// EndDate without StartDate must fail
	if err := svc.BalanceStatement(ctx, StatementOptions{Cluster: "c1", EndDate: "2026-06-01"}, &buf); err == nil {
		t.Fatalf("expected EndDate without StartDate to fail")
	}

	// StartDate + EndDate passes explicit end= to sreport
	buf.Reset()
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj1", User: "alice", StartDate: "2026-01-01", EndDate: "2026-03-31",
	}, &buf); err != nil {
		t.Fatalf("BalanceStatement with EndDate: %v", err)
	}
	if !strings.Contains(seenSreportArgs, "end=2026-03-31") {
		t.Fatalf("expected end=2026-03-31 in sreport args, got %s", seenSreportArgs)
	}

	// BalanceRequest forwards cluster to UserDefaultAccount
	buf.Reset()
	ok, err := svc.BalanceRequestWithOptions(ctx, "remote-cluster", "", 10, "cpu", "text", false, &buf, &bytes.Buffer{})
	if err != nil || !ok {
		t.Fatalf("BalanceRequestWithOptions: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(seenUserDefaultCluster, "cluster=remote-cluster") {
		t.Fatalf("expected cluster=remote-cluster in default account query, got %q", seenUserDefaultCluster)
	}
}

func TestMultiNodeGPUEstimateTypedTRESAndBillingWeights(t *testing.T) {
	// ValidateTRES accepts typed GPU, node, license/* and rejects mem
	for _, good := range []string{"cpu", "billing", "node", "gres/gpu", "gres/gpu:a100", "gres/gpu:h100_sxm", "license/matlab"} {
		if err := ValidateTRES(good); err != nil {
			t.Errorf("ValidateTRES(%q) unexpected err: %v", good, err)
		}
	}
	for _, bad := range []string{"mem", "gres/gpu:", "license/", "cpu,gpu", "../bad"} {
		if err := ValidateTRES(bad); err == nil {
			t.Errorf("ValidateTRES(%q) expected error", bad)
		}
	}

	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				if name == "scontrol" {
					return "PartitionName=gpu Default=YES TRESBillingWeights=CPU=1.0,GRES/gpu=4.0\n", nil
				}
				return "", fmt.Errorf("unexpected: %s %v", name, args)
			}},
			Scontrol: "scontrol",
		},
	}

	ctx := context.Background()

	// Multi-node --gres=gpu:2 with -N 4 and 3 hours -> 2 * 4 * 3 = 24 GPU-hours
	tmp := filepath.Join(t.TempDir(), "multinode.sh")
	_ = os.WriteFile(tmp, []byte("#!/bin/bash\n#SBATCH -N 4\n#SBATCH -t 03:00:00\n#SBATCH --gres=gpu:a100:2\n#SBATCH -p gpu\n"), 0o644)
	_, gpuHrs, err := svc.EstimateScriptTRES(ctx, tmp, "c1", "gres/gpu:a100", &bytes.Buffer{})
	if err != nil || gpuHrs != 24 {
		t.Fatalf("multi-node --gres estimate = %d, %v; want 24", gpuHrs, err)
	}

	// Implicit-1 --gres=gpu, --gres=gpu:a100, and comma-separated --gpus
	if got := ParseSbatchGPUCount("gres", "gpu"); got != 1 {
		t.Fatalf("ParseSbatchGPUCount(gres, gpu) = %d, want 1", got)
	}
	if got := ParseSbatchGPUCount("gres", "gpu:a100"); got != 1 {
		t.Fatalf("ParseSbatchGPUCount(gres, gpu:a100) = %d, want 1", got)
	}
	if got := ParseSbatchGPUCount("gpus", "a100:2,v100:1"); got != 3 {
		t.Fatalf("ParseSbatchGPUCount(gpus, a100:2,v100:1) = %d, want 3", got)
	}

	// EstimateScriptTRES rejects unsupported TRES
	if _, _, err := svc.EstimateScriptTRES(ctx, tmp, "c1", "bogus", &bytes.Buffer{}); err == nil {
		t.Fatalf("expected EstimateScriptTRES to reject bogus TRES")
	}

	// Job-total --gpus=2 with -N 4 and 3 hours -> 2 * 3 = 6 GPU-hours
	tmpTotal := filepath.Join(t.TempDir(), "totalgpu.sh")
	_ = os.WriteFile(tmpTotal, []byte("#!/bin/bash\n#SBATCH -N 4\n#SBATCH -t 03:00:00\n#SBATCH --gpus=2\n"), 0o644)
	_, totalGPUHrs, err := svc.EstimateScriptTRES(ctx, tmpTotal, "c1", "gres/gpu", &bytes.Buffer{})
	if err != nil || totalGPUHrs != 6 {
		t.Fatalf("job-total --gpus estimate = %d, %v; want 6", totalGPUHrs, err)
	}

	// Billing estimate: 4 tasks * 2 CPUs * 2h = 16 CPU-hrs (*1.0) + 2 GPUs * 2h = 4 GPU-hrs (*4.0) = 32 billing-hrs
	tmpBill := filepath.Join(t.TempDir(), "billing.sh")
	_ = os.WriteFile(tmpBill, []byte("#!/bin/bash\n#SBATCH -n 4\n#SBATCH -c 2\n#SBATCH -t 02:00:00\n#SBATCH --gpus=2\n#SBATCH -p gpu\n"), 0o644)
	_, billHrs, err := svc.EstimateScriptTRES(ctx, tmpBill, "c1", "billing", &bytes.Buffer{})
	if err != nil || billHrs != 32 {
		t.Fatalf("billing estimate = %d, %v; want 32", billHrs, err)
	}

	// ClusterBillingWeights formatting
	rows, err := svc.ClusterBillingWeights(ctx, "c1", "")
	if err != nil || len(rows) != 1 || rows[0].TRESBillingWeights != "CPU=1.0,GRES/gpu=4.0" {
		t.Fatalf("ClusterBillingWeights = %+v, err=%v", rows, err)
	}
	var buf bytes.Buffer
	if err := FormatBillingWeights(rows, "text", &buf); err != nil || !strings.Contains(buf.String(), "GRES/gpu=4.0") {
		t.Fatalf("FormatBillingWeights text failed: %v\n%s", err, buf.String())
	}
}

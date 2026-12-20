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

type failModifyAccountBackend struct {
	*slurm.FakeSlurm
	failAcct string
}

func (f *failModifyAccountBackend) SetAccountLimits(ctx context.Context, cluster, account string, updates []slurm.LimitUpdate) error {
	if f.failAcct != "" && strings.EqualFold(account, f.failAcct) {
		return fmt.Errorf("simulated slurmdbd failure")
	}
	return f.FakeSlurm.SetAccountLimits(ctx, cluster, account, updates)
}

func TestTransferAtomicAndRollback(t *testing.T) {
	t.Parallel()
	fake := slurm.NewFakeSlurm()
	fake.AddAccount("c1", &slurm.FakeAccount{Name: "acct-a", ParentName: "root", AssocID: 42, CPULimit: "6000"})
	fake.AddAccount("c1", &slurm.FakeAccount{Name: "acct-b", ParentName: "root", AssocID: 43, CPULimit: "1200"})
	backend := &failModifyAccountBackend{FakeSlurm: fake}
	audit := NewMemoryAuditLedger()
	svc := &Service{Backend: backend, Locker: NewMemoryLocker(), Audit: audit}

	ctx := context.Background()

	// Reject self-transfer
	if err := svc.Transfer(ctx, "c1", "acct-a", "ACCT-A", "5", "cpu", "self"); err == nil {
		t.Fatalf("expected self-transfer to fail")
	}

	// Happy path: transfer 20 hours (1200 mins) from acct-a to acct-b
	if err := svc.Transfer(ctx, "c1", "acct-a", "acct-b", "20", "cpu", "Q2 rebalance"); err != nil {
		t.Fatalf("transfer failed: %v", err)
	}
	a, _ := fake.GetAccount("c1", "acct-a")
	b, _ := fake.GetAccount("c1", "acct-b")
	if a.CPULimit != "4800" || b.CPULimit != "2400" {
		t.Fatalf("unexpected limits after transfer: a=%s b=%s", a.CPULimit, b.CPULimit)
	}

	// Rollback path: destination credit fails -> source must be restored
	backend.failAcct = "acct-b"
	if err := svc.Transfer(ctx, "c1", "acct-a", "acct-b", "10", "cpu", "should rollback"); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("expected rollback error, got: %v", err)
	}
	a, _ = fake.GetAccount("c1", "acct-a")
	b, _ = fake.GetAccount("c1", "acct-b")
	if a.CPULimit != "4800" || b.CPULimit != "2400" {
		t.Fatalf("limits not restored after rollback: a=%s b=%s", a.CPULimit, b.CPULimit)
	}

	res, err := svc.QueryAudit(AuditFilter{Cluster: "c1"})
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	if len(res.Entries) != 4 {
		t.Fatalf("expected 4 audit entries (transfer_out, transfer_in, transfer_out, transfer_rollback), got %d", len(res.Entries))
	}
	if res.Entries[0].Op != "transfer_out" || res.Entries[1].Op != "transfer_in" || res.Entries[3].Op != "transfer_rollback" {
		t.Fatalf("unexpected audit ops: %+v", res.Entries)
	}
}

func TestAuditQueryAndFormats(t *testing.T) {
	t.Parallel()
	audit := NewMemoryAuditLedger()
	svc := &Service{Audit: audit}

	seed := []AuditEntry{
		{Timestamp: "2026-01-10T10:00:00Z", Op: "deposit", Actor: "admin", Host: "h1", Cluster: "c1", Account: "proj1", TRES: "cpu", DeltaHours: 100, BeforeMins: 0, AfterMins: 6000, Reason: "grant"},
		{Timestamp: "2026-02-15T12:00:00Z", Op: "deduct", Actor: "admin", Host: "h1", Cluster: "c1", Account: "proj1", TRES: "gres/gpu:a100", DeltaHours: -5, BeforeMins: 600, AfterMins: 300, Reason: "trim"},
		{Timestamp: "2026-03-20T15:00:00Z", Op: "refund", Actor: "ops", Host: "h1", Cluster: "c2", Account: "proj2", TRES: "billing", DeltaHours: 10, BeforeMins: 0, AfterMins: 600, JobID: 555, Reason: "node fail"},
	}
	for _, e := range seed {
		if err := audit.Record(e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	got, err := svc.QueryAudit(AuditFilter{Cluster: "c1", StartDate: "2026-02-01", EndDate: "2026-02-28"})
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Op != "deduct" {
		t.Fatalf("filtered QueryAudit = %+v, err=%v", got, err)
	}

	limited, err := svc.QueryAudit(AuditFilter{Limit: 2})
	if err != nil || len(limited.Entries) != 2 || limited.Entries[0].Op != "deduct" || limited.Entries[1].Op != "refund" {
		t.Fatalf("limited QueryAudit = %+v, err=%v", limited, err)
	}

	var buf bytes.Buffer
	if err := FormatAudit(limited.Entries, "json", &buf); err != nil {
		t.Fatalf("FormatAudit json: %v", err)
	}
	var decoded []AuditEntry
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || len(decoded) != 2 {
		t.Fatalf("invalid audit JSON: %v\n%s", err, buf.String())
	}

	buf.Reset()
	if err := FormatAudit(limited.Entries, "csv", &buf); err != nil {
		t.Fatalf("FormatAudit csv: %v", err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(recs) != 3 || recs[0][0] != "ts" {
		t.Fatalf("invalid audit CSV: err=%v recs=%v", err, recs)
	}

	buf.Reset()
	if err := FormatAudit(limited.Entries, "text", &buf); err != nil {
		t.Fatalf("FormatAudit text: %v", err)
	}
	if !strings.Contains(buf.String(), "job=555 node fail") {
		t.Fatalf("missing job reason in audit text:\n%s", buf.String())
	}
}

func TestProjectHierarchyModifySuspendResumeAndCoordinators(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:         "subproj",
		ParentName:   "dept-a",
		AssocID:      42,
		CPULimit:     "6000",
		Coordinators: []string{"pi1", "pi2"},
	})

	ctx := context.Background()

	// Reject leading-dash identifiers on admin commands
	if err := svc.ProjectCreate(ctx, ProjectCreateOptions{Cluster: "c1", Account: "-evil"}); err == nil {
		t.Fatalf("expected leading-dash account to be rejected")
	}
	if err := svc.ClusterCreate(ctx, "-badcluster"); err == nil {
		t.Fatalf("expected leading-dash cluster to be rejected")
	}

	// Create sub-account with metadata/policy
	if err := svc.ProjectCreate(ctx, ProjectCreateOptions{
		Cluster:     "c1",
		Account:     "newsub",
		Parent:      "dept-a",
		Org:         "physics",
		Description: "High Energy",
		QOS:         "normal,high",
		DefaultQOS:  "normal",
		Fairshare:   "50",
	}); err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	created, ok := fake.GetAccount("c1", "newsub")
	if !ok || created.ParentName != "dept-a" || created.Policy.Org != "physics" || created.Policy.QOS != "normal,high" {
		t.Fatalf("unexpected created account: %+v ok=%v", created, ok)
	}

	// Modify project
	if err := svc.ProjectModify(ctx, ProjectModifyOptions{
		Cluster: "c1", Account: "subproj", MaxJobs: "100", MaxSubmitJobs: "200", GrpTRES: "cpu=64,gres/gpu=4",
	}); err != nil {
		t.Fatalf("ProjectModify: %v", err)
	}
	mod, _ := fake.GetAccount("c1", "subproj")
	if mod.Policy.MaxJobs != "100" || mod.Policy.GrpTRES != "cpu=64,gres/gpu=4" {
		t.Fatalf("unexpected modified policy: %+v", mod.Policy)
	}

	// Suspend & Resume
	if err := svc.ProjectSuspend(ctx, "c1", "subproj", "budget review"); err != nil {
		t.Fatalf("ProjectSuspend: %v", err)
	}
	susp, _ := fake.GetAccount("c1", "subproj")
	if susp.MaxSubmitJobs != 0 {
		t.Fatalf("expected MaxSubmitJobs=0, got %d", susp.MaxSubmitJobs)
	}
	if err := svc.ProjectResume(ctx, "c1", "subproj", "approved"); err != nil {
		t.Fatalf("ProjectResume: %v", err)
	}
	resumed, _ := fake.GetAccount("c1", "subproj")
	if resumed.MaxSubmitJobs != -1 {
		t.Fatalf("expected MaxSubmitJobs=-1, got %d", resumed.MaxSubmitJobs)
	}

	// Coordinators
	if err := svc.ProjectCoordinatorAdd(ctx, "subproj", "pi3"); err != nil {
		t.Fatalf("ProjectCoordinatorAdd: %v", err)
	}
	if err := svc.ProjectCoordinatorDel(ctx, "subproj", "pi2"); err != nil {
		t.Fatalf("ProjectCoordinatorDel: %v", err)
	}
	coords, err := svc.ProjectCoordinators(ctx, "subproj")
	if err != nil {
		t.Fatalf("ProjectCoordinators: %v", err)
	}
	var buf bytes.Buffer
	if err := FormatCoordinators(coords, "json", &buf); err != nil {
		t.Fatalf("FormatCoordinators: %v", err)
	}
	var decoded []CoordinatorRow
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || len(decoded) != 1 || len(decoded[0].Coordinators) != 2 {
		t.Fatalf("unexpected coordinator JSON: %v %s", err, buf.String())
	}
}

func TestUserCRUDAndPipeFormattedLists(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("very-long-cluster-name-exceeding-30-chars", &slurm.FakeAccount{
		Name:       "very-long-account-name-exceeding-30-chars",
		ParentName: "root",
		AssocID:    1,
	})
	fake.Users["alice"] = UserRow{User: "alice", DefaultAccount: "", AdminLevel: "None"}
	fake.Users["bob"] = UserRow{User: "bob", DefaultAccount: "very-long-default-account-name", AdminLevel: "Operator"}

	ctx := context.Background()
	if err := svc.UserCreateWithOptions(ctx, UserCreateOptions{
		Cluster: "c1", Account: "proj1", Username: "charlie", AdminLevel: "Operator", Fairshare: "10",
	}); err != nil {
		t.Fatalf("UserCreateWithOptions: %v", err)
	}
	if err := svc.UserModify(ctx, UserModifyOptions{
		Cluster: "c1", Account: "proj1", Username: "charlie", DefaultAccount: "proj2", MaxTRESMins: "cpu=6000",
	}); err != nil {
		t.Fatalf("UserModify: %v", err)
	}
	if err := svc.UserDelete(ctx, "c1", "proj1", "charlie"); err != nil {
		t.Fatalf("UserDelete: %v", err)
	}

	// Pipe-delimited JSON lists preserve long names and empty DefaultAccount
	projects, raw, err := svc.ProjectList(ctx, "very-long-cluster-name-exceeding-30-chars", false, true)
	if err != nil {
		t.Fatalf("ProjectList: %v", err)
	}
	var buf bytes.Buffer
	if err := FormatProjects(projects, raw, "json", &buf); err != nil {
		t.Fatalf("FormatProjects json: %v", err)
	}
	if !strings.Contains(buf.String(), "very-long-account-name-exceeding-30-chars") {
		t.Fatalf("long account name truncated:\n%s", buf.String())
	}

	users, rawUsers, err := svc.UserList(ctx, "c1", "", "", false, true)
	if err != nil {
		t.Fatalf("UserList: %v", err)
	}
	buf.Reset()
	if err := FormatUsers(users, rawUsers, "json", &buf); err != nil {
		t.Fatalf("FormatUsers json: %v", err)
	}
	var decoded []UserRow
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || len(decoded) != 2 {
		t.Fatalf("unexpected users JSON: %v\n%s", err, buf.String())
	}
	var alice UserRow
	for _, u := range decoded {
		if u.User == "alice" {
			alice = u
		}
	}
	if alice.DefaultAccount != "" || alice.AdminLevel != "None" {
		t.Fatalf("empty DefaultAccount shifted columns: %+v", alice)
	}
}

func TestBalanceCommittedEndDateAndClusterDefaultAccount(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:       "proj1",
		ParentName: "root",
		AssocID:    1,
		CPULimit:   "6000",
		CPURawMins: 600,
		CPURunMins: 1200,
		Users: map[string]slurm.FakeUserUsage{
			"alice": {CPURawMins: 600},
		},
	})
	fake.AddAccount("remote-cluster", &slurm.FakeAccount{
		Name:       "proj1",
		ParentName: "root",
		AssocID:    2,
		CPULimit:   "6000",
		CPURawMins: 600,
	})
	fake.DefaultAccts["remote-cluster|"] = "proj1"
	svc.Host = NewStaticHostInfo("alice", "", "h1")
	fake.History["c1"] = []slurm.UsageRow{
		{Account: "PROJ1", User: "", UsedMins: 600},
		{Account: "PROJ1", User: "alice", UsedMins: 600},
	}

	ctx := context.Background()

	// --committed in JSON shows Running=20 and EffectiveAvailable=70 (100 - 10 - 20)
	rep, err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj1", User: "alice", ShowCommitted: true,
	})
	if err != nil {
		t.Fatalf("BalanceStatement --committed: %v", err)
	}
	var buf bytes.Buffer
	if err := FormatBalanceReport(rep, "json", &buf); err != nil {
		t.Fatalf("FormatBalanceReport json: %v", err)
	}
	var report BalanceReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal committed JSON: %v", err)
	}
	if len(report.Accounts) != 1 || report.Accounts[0].Running == nil || *report.Accounts[0].Running != 20 || *report.Accounts[0].EffectiveAvailable != 70 {
		t.Fatalf("unexpected committed report: %+v", report.Accounts)
	}

	// EndDate without StartDate must fail
	if _, err := svc.BalanceStatement(ctx, StatementOptions{Cluster: "c1", EndDate: "2026-06-01"}); err == nil {
		t.Fatalf("expected EndDate without StartDate to fail")
	}

	// StartDate + EndDate preserves explicit EndDate on report
	rep, err = svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj1", User: "alice", StartDate: "2026-01-01", EndDate: "2026-03-31",
	})
	if err != nil {
		t.Fatalf("BalanceStatement with EndDate: %v", err)
	}
	if rep.EndDate != "2026-03-31" {
		t.Fatalf("expected EndDate=2026-03-31, got %q", rep.EndDate)
	}

	// BalanceRequest forwards cluster to UserDefaultAccount
	fake.DefaultAccts["remote-cluster|envuser"] = "proj1"
	svc.Host = NewStaticHostInfo("alice", "envuser", "h1")
	res, err := svc.BalanceRequest(ctx, BalanceCheckRequest{
		Cluster: "remote-cluster", RequestedHours: 10, TRES: "cpu",
	})
	if err != nil || !res.Sufficient || res.ExpectedBalance != 80 {
		t.Fatalf("BalanceRequest: %+v err=%v", res, err)
	}
	sawClusterDefault := false
	for _, call := range fake.Calls {
		if strings.Contains(call, "DefaultAccount remote-cluster") {
			sawClusterDefault = true
		}
	}
	if !sawClusterDefault {
		t.Fatalf("expected DefaultAccount call for remote-cluster, calls=%v", fake.Calls)
	}
}

func TestMultiNodeGPUEstimateTypedTRESAndBillingWeights(t *testing.T) {
	t.Parallel()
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

	svc, fake, _ := newFakeService()
	fake.Billing["c1"] = []slurm.BillingWeight{
		{
			Cluster:   "c1",
			Partition: "gpu",
			Default:   true,
			Spec:      "CPU=1.0,GRES/gpu=4.0",
			Weights:   map[string]float64{"cpu": 1.0, "gres/gpu": 4.0},
		},
	}

	ctx := context.Background()

	// Multi-node --gres=gpu:2 with -N 4 and 3 hours -> 2 * 4 * 3 = 24 GPU-hours
	tmp := filepath.Join(t.TempDir(), "multinode.sh")
	_ = os.WriteFile(tmp, []byte("#!/bin/bash\n#SBATCH -N 4\n#SBATCH -t 03:00:00\n#SBATCH --gres=gpu:a100:2\n#SBATCH -p gpu\n"), 0o644)
	est, err := svc.EstimateScript(ctx, tmp, "c1", "gres/gpu:a100")
	if err != nil || est.Hours != 24 {
		t.Fatalf("multi-node --gres estimate = %+v, %v; want 24", est, err)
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

	// EstimateScript rejects unsupported TRES
	if _, err := svc.EstimateScript(ctx, tmp, "c1", "bogus"); err == nil {
		t.Fatalf("expected EstimateScript to reject bogus TRES")
	}

	// Job-total --gpus=2 with -N 4 and 3 hours -> 2 * 3 = 6 GPU-hours
	tmpTotal := filepath.Join(t.TempDir(), "totalgpu.sh")
	_ = os.WriteFile(tmpTotal, []byte("#!/bin/bash\n#SBATCH -N 4\n#SBATCH -t 03:00:00\n#SBATCH --gpus=2\n"), 0o644)
	estTotal, err := svc.EstimateScript(ctx, tmpTotal, "c1", "gres/gpu")
	if err != nil || estTotal.Hours != 6 {
		t.Fatalf("job-total --gpus estimate = %+v, %v; want 6", estTotal, err)
	}

	// Billing estimate: 4 tasks * 2 CPUs * 2h = 16 CPU-hrs (*1.0) + 2 GPUs * 2h = 4 GPU-hrs (*4.0) = 32 billing-hrs
	tmpBill := filepath.Join(t.TempDir(), "billing.sh")
	_ = os.WriteFile(tmpBill, []byte("#!/bin/bash\n#SBATCH -n 4\n#SBATCH -c 2\n#SBATCH -t 02:00:00\n#SBATCH --gpus=2\n#SBATCH -p gpu\n"), 0o644)
	estBill, err := svc.EstimateScript(ctx, tmpBill, "c1", "billing")
	if err != nil || estBill.Hours != 32 {
		t.Fatalf("billing estimate = %+v, %v; want 32", estBill, err)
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

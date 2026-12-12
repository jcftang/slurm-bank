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
	"sync"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

func TestBillingTRESDepositAndDeduct(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	billingLimit := "unset"
	used := "120"
	run := "60"

	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacctmgr":
					if strings.Contains(joined, "list associations") {
						bf := ""
						if billingLimit != "unset" {
							bf = "billing=" + billingLimit
						}
						return fmt.Sprintf("acct1|||root|42|6000|%s\n", bf), nil
					}
					if strings.Contains(joined, "list cluster") {
						return "c1|billing=100,cpu=64,gres/gpu=4\n", nil
					}
					if strings.Contains(joined, "modify account") {
						for _, a := range args {
							if strings.HasPrefix(a, "GrpTRESMins=billing=") {
								billingLimit = strings.TrimPrefix(a, "GrpTRESMins=billing=")
							}
						}
						return "", nil
					}
				case "scontrol":
					return "PriorityType = priority/multifactor\nAccountingStorageTRES = billing,gres/gpu,cpu\nAccountingStorageEnforce = safe\n", nil
				case "sshare":
					lf := ""
					if billingLimit != "unset" {
						lf = "billing=" + billingLimit
					}
					return fmt.Sprintf("CLUSTER: c1\n42||%s|billing=%s|billing=%s\n", lf, used, run), nil
				}
				return "", fmt.Errorf("unexpected: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Scontrol: "scontrol",
		},
	}

	ctx := context.Background()
	// Init deposit: 120 used + 60 run + 2 safety + 600 deposit = 782
	if err := svc.DepositWithReason(ctx, "c1", "acct1", "10", "billing", "Q1 grant"); err != nil {
		t.Fatalf("billing deposit failed: %v", err)
	}
	if billingLimit != "782" {
		t.Fatalf("billingLimit = %s, want 782", billingLimit)
	}

	// Deduct 5 hours (300 min) -> 482
	if err := svc.DeductWithReason(ctx, "c1", "acct1", "5", "billing", "rebalance"); err != nil {
		t.Fatalf("billing deduct failed: %v", err)
	}
	if billingLimit != "482" {
		t.Fatalf("billingLimit = %s, want 482", billingLimit)
	}

	// Over-deduct 6 hours (360 min > 300 withdrawable) -> must fail
	if err := svc.Deduct(ctx, "c1", "acct1", "6", "billing"); err == nil {
		t.Fatalf("expected billing over-deduct to fail")
	}

	// Verify audit log has 2 valid JSONL entries
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 audit lines, got %d", len(lines))
	}
	var e1, e2 AuditEntry
	if err := json.Unmarshal([]byte(lines[0]), &e1); err != nil {
		t.Fatalf("unmarshal audit line 1: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &e2); err != nil {
		t.Fatalf("unmarshal audit line 2: %v", err)
	}
	if e1.Op != "deposit" || e1.TRES != "billing" || e1.Reason != "Q1 grant" || e1.AfterMins != 782 {
		t.Fatalf("unexpected audit entry 1: %+v", e1)
	}
	if e2.Op != "deduct" || e2.DeltaHours != -5 || e2.Reason != "rebalance" || e2.AfterMins != 482 {
		t.Fatalf("unexpected audit entry 2: %+v", e2)
	}
}

func TestBalanceStatementTRESAndFormats(t *testing.T) {
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacctmgr":
					if strings.Contains(joined, "GrpTRESMins") {
						return "proj-gpu||gres/gpu=6000,billing=12000|\n", nil
					}
					if strings.Contains(joined, "list accounts withassoc") {
						return "proj-gpu|alice|\nproj-gpu|bob|\n", nil
					}
				case "sshare":
					return "CLUSTER: c1\nproj-gpu||gres/gpu=600,billing=1200\nproj-gpu|alice|gres/gpu=120,billing=240\nproj-gpu|bob|gres/gpu=60,billing=120\n", nil
				case "sreport":
					return "c1|proj-gpu||x|gres/gpu|600|\nc1|proj-gpu|alice|x|gres/gpu|120|\n", nil
				}
				return "", fmt.Errorf("unexpected: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Sreport:  "sreport",
		},
	}

	ctx := context.Background()

	// GPU balance text
	var buf bytes.Buffer
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "gres/gpu", Format: "text",
	}, &buf); err != nil {
		t.Fatalf("GPU text statement failed: %v", err)
	}
	if !strings.Contains(buf.String(), "(GPU hrs)") || !strings.Contains(buf.String(), "90") {
		t.Fatalf("unexpected GPU text output:\n%s", buf.String())
	}

	// Billing balance JSON
	buf.Reset()
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "billing", Format: "json",
	}, &buf); err != nil {
		t.Fatalf("billing JSON statement failed: %v", err)
	}
	var report BalanceReportJSON
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	if report.TRES != "billing" || len(report.Accounts) != 1 || *report.Accounts[0].Available != 180 {
		t.Fatalf("unexpected JSON report: %+v", report)
	}

	// Billing balance CSV
	buf.Reset()
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "billing", Format: "csv",
	}, &buf); err != nil {
		t.Fatalf("billing CSV statement failed: %v", err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(recs) != 3 || recs[0][0] != "user" {
		t.Fatalf("unexpected CSV: err=%v recs=%v", err, recs)
	}

	// Historical GPU sreport
	buf.Reset()
	if err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "gres/gpu", StartDate: "2026-01-01",
	}, &buf); err != nil {
		t.Fatalf("GPU sreport failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Time reported in GPU Hours") {
		t.Fatalf("missing GPU Hours header:\n%s", buf.String())
	}
}

func TestProjectExpireAllAndLockContention(t *testing.T) {
	lockDir := t.TempDir()
	t.Setenv("SLURMBANK_LOCK_DIR", lockDir)
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	var lastModify string
	cpuLimit := "6000"
	tresLimit := "gres/gpu=1200,billing=2400"
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				if strings.Contains(joined, "list associations") {
					return fmt.Sprintf("acct1|||root|42|%s|%s\n", cpuLimit, tresLimit), nil
				}
				if strings.Contains(joined, "modify account") {
					lastModify = joined
					for _, a := range args {
						if strings.HasPrefix(a, "GrpCPUMins=") {
							cpuLimit = strings.TrimPrefix(a, "GrpCPUMins=")
						}
						if strings.HasPrefix(a, "GrpTRESMins=") {
							tresLimit = strings.TrimPrefix(a, "GrpTRESMins=")
						}
					}
					return "", nil
				}
				return "", nil
			}},
			Sacctmgr: "sacctmgr",
		},
	}

	// Hold lock externally -> expire must fail with contention
	held, err := AcquireAccountLock("c1", "acct1")
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	if err := svc.ProjectExpireWithOptions(context.Background(), "c1", "acct1", "all", "ended"); err == nil {
		t.Fatalf("expected expire to fail under lock contention")
	}
	held.Release()

	// Now expire -r all succeeds and zeroes CPU + GPU + billing
	if err := svc.ProjectExpireWithOptions(context.Background(), "c1", "acct1", "all", "ended"); err != nil {
		t.Fatalf("expire -r all failed: %v", err)
	}
	if !strings.Contains(lastModify, "GrpCPUMins=0") || !strings.Contains(lastModify, "GrpTRESMins=gres/gpu=0,billing=0") {
		t.Fatalf("unexpected modify command: %s", lastModify)
	}
	entries, err := QueryAudit(AuditFilter{Account: "acct1", Op: "expire"})
	if err != nil || len(entries) != 3 {
		t.Fatalf("expected 3 per-TRES expire audit entries, got %d (err=%v)", len(entries), err)
	}
	if entries[0].TRES != "cpu" || entries[0].BeforeMins != 6000 || entries[0].AfterMins != 0 || entries[0].DeltaHours != -100 {
		t.Fatalf("unexpected cpu expire audit entry: %+v", entries[0])
	}
	if entries[1].TRES != "gres/gpu" || entries[1].BeforeMins != 1200 || entries[1].AfterMins != 0 {
		t.Fatalf("unexpected gpu expire audit entry: %+v", entries[1])
	}
	if entries[2].TRES != "billing" || entries[2].BeforeMins != 2400 || entries[2].AfterMins != 0 {
		t.Fatalf("unexpected billing expire audit entry: %+v", entries[2])
	}
}

func TestRefundJobGPUAndDuplicateProtection(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	gpuLimit := "6000"
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacct":
					// 2 GPUs * 02:00:00 elapsed = 4 GPU-hours = 240 GPU-minutes
					return "acct1|billing=20,cpu=8,gres/gpu=2|02:00:00\n", nil
				case "sacctmgr":
					if strings.Contains(joined, "list associations") {
						return fmt.Sprintf("acct1|||root|42|6000|gres/gpu=%s\n", gpuLimit), nil
					}
					if strings.Contains(joined, "list cluster") {
						return "c1|billing=100,cpu=64,gres/gpu=4\n", nil
					}
					if strings.Contains(joined, "modify account") {
						for _, a := range args {
							if strings.HasPrefix(a, "GrpTRESMins=gres/gpu=") {
								gpuLimit = strings.TrimPrefix(a, "GrpTRESMins=gres/gpu=")
							}
						}
						return "", nil
					}
				case "scontrol":
					return "PriorityType = priority/multifactor\nAccountingStorageTRES = gres/gpu,billing,cpu\nAccountingStorageEnforce = safe\n", nil
				case "sshare":
					return fmt.Sprintf("CLUSTER: c1\n42||gres/gpu=%s|gres/gpu=0|gres/gpu=0\n", gpuLimit), nil
				}
				return "", fmt.Errorf("unexpected: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Scontrol: "scontrol",
			Sacct:    "sacct",
		},
	}

	ctx := context.Background()
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "node crash", false); err != nil {
		t.Fatalf("first GPU refund failed: %v", err)
	}
	if gpuLimit != "6240" {
		t.Fatalf("gpuLimit = %s, want 6240", gpuLimit)
	}

	// Second refund of same job must fail without --force
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "accidental retry", false); err == nil || !strings.Contains(err.Error(), "already refunded") {
		t.Fatalf("expected duplicate refund error, got: %v", err)
	}
	if gpuLimit != "6240" {
		t.Fatalf("duplicate refund mutated gpuLimit to %s", gpuLimit)
	}

	// With --force it succeeds
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "manual override", true); err != nil {
		t.Fatalf("forced refund failed: %v", err)
	}
	if gpuLimit != "6480" {
		t.Fatalf("gpuLimit after forced refund = %s, want 6480", gpuLimit)
	}
}

func TestSbatchGRESParsingAndGPUEstimate(t *testing.T) {
	cases := []struct {
		line string
		want int64
	}{
		{"#SBATCH --gres=gpu:2\n", 2},
		{"#SBATCH --gres=gpu:a100:4\n", 4},
		{"#SBATCH --gpus=3\n", 3},
		{"#SBATCH -G 2\n", 2},
		{"#SBATCH -G h100:8\n", 8},
	}
	for _, tc := range cases {
		d, err := ParseSbatch(strings.NewReader("#!/bin/bash\n#SBATCH -t 02:00:00\n" + tc.line))
		if err != nil {
			t.Fatalf("ParseSbatch(%q): %v", tc.line, err)
		}
		if d.GPUs != tc.want {
			t.Errorf("ParseSbatch(%q).GPUs = %d, want %d", tc.line, d.GPUs, tc.want)
		}
	}

	tmp := filepath.Join(t.TempDir(), "gpu.sh")
	_ = os.WriteFile(tmp, []byte("#!/bin/bash\n#SBATCH -t 03:00:00\n#SBATCH --gres=gpu:a100:2\n#SBATCH -A gpuacct\n"), 0o644)
	svc := &Service{}
	_, hrs, err := svc.EstimateScriptTRES(context.Background(), tmp, "", "gres/gpu", &bytes.Buffer{})
	if err != nil || hrs != 6 {
		t.Fatalf("EstimateScriptTRES = %d, %v; want 6", hrs, err)
	}
}

func TestConcurrentAuditWrites(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "concurrent.jsonl")
	t.Setenv("SLURMBANK_AUDIT_LOG", auditPath)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := recordAudit(AuditEntry{
				Op:         "deposit",
				Cluster:    "c1",
				Account:    "acct1",
				TRES:       "cpu",
				DeltaHours: int64(id + 1),
			}); err != nil {
				t.Errorf("recordAudit %d: %v", id, err)
			}
		}(i)
	}
	wg.Wait()

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 16 {
		t.Fatalf("expected 16 JSONL lines, got %d", len(lines))
	}
	for i, line := range lines {
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line %d corrupted JSON: %v", i, err)
		}
	}
}

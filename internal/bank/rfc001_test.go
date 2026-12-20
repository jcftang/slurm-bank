package bank

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

func TestBillingTRESDepositAndDeduct(t *testing.T) {
	t.Parallel()
	svc, fake, audit := newFakeService()
	fake.Configs["c1"] = slurm.Config{
		ClusterName:              "c1",
		PriorityType:             "priority/multifactor",
		AccountingStorageTRES:    []string{"billing", "gres/gpu", "cpu"},
		AccountingStorageEnforce: []string{"safe"},
	}
	fake.ClusterTRESMap["c1"] = "billing=100,cpu=64,gres/gpu=4"
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:        "acct1",
		ParentName:  "root",
		AssocID:     42,
		CPULimit:    "6000",
		TRESRawMins: map[string]int64{"billing": 120},
		TRESRunMins: map[string]int64{"billing": 60},
	})

	ctx := context.Background()
	// Init deposit: 120 used + 60 run + 2 safety + 600 deposit = 782
	if err := svc.Deposit(ctx, "c1", "acct1", "10", "billing", "Q1 grant"); err != nil {
		t.Fatalf("billing deposit failed: %v", err)
	}
	acct, _ := fake.GetAccount("c1", "acct1")
	if acct.TRESLimits["billing"] != "782" {
		t.Fatalf("billingLimit = %s, want 782", acct.TRESLimits["billing"])
	}

	// Deduct 5 hours (300 min) -> 482
	if err := svc.Deduct(ctx, "c1", "acct1", "5", "billing", "rebalance"); err != nil {
		t.Fatalf("billing deduct failed: %v", err)
	}
	acct, _ = fake.GetAccount("c1", "acct1")
	if acct.TRESLimits["billing"] != "482" {
		t.Fatalf("billingLimit = %s, want 482", acct.TRESLimits["billing"])
	}

	// Over-deduct 6 hours (360 min > 300 withdrawable) -> must fail
	if err := svc.Deduct(ctx, "c1", "acct1", "6", "billing", ""); err == nil {
		t.Fatalf("expected billing over-deduct to fail")
	}

	entries := audit.Entries()
	if len(entries) != 2 {
		t.Fatalf("expected 2 audit entries, got %d", len(entries))
	}
	if entries[0].Op != "deposit" || entries[0].TRES != "billing" || entries[0].Reason != "Q1 grant" || entries[0].AfterMins != 782 {
		t.Fatalf("unexpected audit entry 1: %+v", entries[0])
	}
	if entries[1].Op != "deduct" || entries[1].DeltaHours != -5 || entries[1].Reason != "rebalance" || entries[1].AfterMins != 482 {
		t.Fatalf("unexpected audit entry 2: %+v", entries[1])
	}
}

func TestBalanceStatementTRESAndFormats(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:        "proj-gpu",
		ParentName:  "root",
		AssocID:     1,
		TRESLimits:  map[string]string{"gres/gpu": "6000", "billing": "12000"},
		TRESRawMins: map[string]int64{"gres/gpu": 600, "billing": 1200},
		Users: map[string]slurm.FakeUserUsage{
			"alice": {TRESRawMins: map[string]int64{"gres/gpu": 120, "billing": 240}},
			"bob":   {TRESRawMins: map[string]int64{"gres/gpu": 60, "billing": 120}},
		},
	})
	fake.History["c1"] = []slurm.UsageRow{
		{Account: "PROJ-GPU", User: "", UsedMins: 600},
		{Account: "PROJ-GPU", User: "alice", UsedMins: 120},
	}

	ctx := context.Background()

	// GPU balance text
	rep, err := svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "gres/gpu",
	})
	if err != nil {
		t.Fatalf("GPU statement failed: %v", err)
	}
	var buf bytes.Buffer
	if err := FormatBalanceReport(rep, "text", &buf); err != nil {
		t.Fatalf("GPU text format failed: %v", err)
	}
	if !strings.Contains(buf.String(), "(GPU hrs)") || !strings.Contains(buf.String(), "90") {
		t.Fatalf("unexpected GPU text output:\n%s", buf.String())
	}

	// Billing balance JSON
	rep, err = svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "billing",
	})
	if err != nil {
		t.Fatalf("billing statement failed: %v", err)
	}
	buf.Reset()
	if err := FormatBalanceReport(rep, "json", &buf); err != nil {
		t.Fatalf("billing JSON format failed: %v", err)
	}
	var report BalanceReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	if report.TRES != "billing" || len(report.Accounts) != 1 || *report.Accounts[0].Available != 180 {
		t.Fatalf("unexpected JSON report: %+v", report)
	}

	// Billing balance CSV
	buf.Reset()
	if err := FormatBalanceReport(rep, "csv", &buf); err != nil {
		t.Fatalf("billing CSV format failed: %v", err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(recs) != 3 || recs[0][0] != "user" {
		t.Fatalf("unexpected CSV: err=%v recs=%v", err, recs)
	}

	// Historical GPU sreport
	rep, err = svc.BalanceStatement(ctx, StatementOptions{
		Cluster: "c1", Account: "proj-gpu", User: "alice", TRES: "gres/gpu", StartDate: "2026-01-01",
	})
	if err != nil {
		t.Fatalf("GPU sreport statement failed: %v", err)
	}
	buf.Reset()
	if err := FormatBalanceReport(rep, "text", &buf); err != nil {
		t.Fatalf("GPU sreport format failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Time reported in GPU Hours") {
		t.Fatalf("missing GPU Hours header:\n%s", buf.String())
	}
}

func TestProjectExpireAllAndLockContention(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:       "acct1",
		ParentName: "root",
		AssocID:    42,
		CPULimit:   "6000",
		TRESLimits: map[string]string{"gres/gpu": "1200", "billing": "2400"},
	})

	// Hold lock externally -> expire must fail with contention
	release, err := svc.Locker.Lock("c1", "acct1")
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	if err := svc.ProjectExpireWithOptions(context.Background(), "c1", "acct1", "all", "ended"); err == nil {
		t.Fatalf("expected expire to fail under lock contention")
	}
	release()

	// Now expire -r all succeeds and zeroes CPU + GPU + billing
	if err := svc.ProjectExpireWithOptions(context.Background(), "c1", "acct1", "all", "ended"); err != nil {
		t.Fatalf("expire -r all failed: %v", err)
	}
	acct, _ := fake.GetAccount("c1", "acct1")
	if acct.CPULimit != "0" || acct.TRESLimits["gres/gpu"] != "0" || acct.TRESLimits["billing"] != "0" {
		t.Fatalf("unexpected limits after expire -r all: cpu=%s tres=%+v", acct.CPULimit, acct.TRESLimits)
	}
	res, err := svc.QueryAudit(AuditFilter{Account: "acct1", Op: "expire"})
	if err != nil || len(res.Entries) != 3 {
		t.Fatalf("expected 3 per-TRES expire audit entries, got %d (err=%v)", len(res.Entries), err)
	}
	byTRES := make(map[string]AuditEntry)
	for _, e := range res.Entries {
		byTRES[e.TRES] = e
	}
	if e := byTRES["cpu"]; e.BeforeMins != 6000 || e.AfterMins != 0 || e.DeltaHours != -100 {
		t.Fatalf("unexpected cpu expire audit entry: %+v", e)
	}
	if e := byTRES["gres/gpu"]; e.BeforeMins != 1200 || e.AfterMins != 0 {
		t.Fatalf("unexpected gpu expire audit entry: %+v", e)
	}
	if e := byTRES["billing"]; e.BeforeMins != 2400 || e.AfterMins != 0 {
		t.Fatalf("unexpected billing expire audit entry: %+v", e)
	}
}

func TestRefundJobGPUAndDuplicateProtection(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.Configs["c1"] = slurm.Config{
		ClusterName:              "c1",
		PriorityType:             "priority/multifactor",
		AccountingStorageTRES:    []string{"gres/gpu", "billing", "cpu"},
		AccountingStorageEnforce: []string{"safe"},
	}
	fake.ClusterTRESMap["c1"] = "billing=100,cpu=64,gres/gpu=4"
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:       "acct1",
		ParentName: "root",
		AssocID:    42,
		CPULimit:   "6000",
		TRESLimits: map[string]string{"gres/gpu": "6000"},
	})
	fake.Jobs["c1"] = map[int64]slurm.FakeJob{
		9876: {
			Account:   "acct1",
			AllocTRES: "billing=20,cpu=8,gres/gpu=2",
			Elapsed:   "02:00:00",
		},
	}

	ctx := context.Background()
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "node crash", false); err != nil {
		t.Fatalf("first GPU refund failed: %v", err)
	}
	acct, _ := fake.GetAccount("c1", "acct1")
	if acct.TRESLimits["gres/gpu"] != "6240" {
		t.Fatalf("gpuLimit = %s, want 6240", acct.TRESLimits["gres/gpu"])
	}

	// Second refund of same job must fail without --force
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "accidental retry", false); err == nil || !strings.Contains(err.Error(), "already refunded") {
		t.Fatalf("expected duplicate refund error, got: %v", err)
	}
	acct, _ = fake.GetAccount("c1", "acct1")
	if acct.TRESLimits["gres/gpu"] != "6240" {
		t.Fatalf("duplicate refund mutated gpuLimit to %s", acct.TRESLimits["gres/gpu"])
	}

	// With --force it succeeds
	if err := svc.RefundJobWithOptions(ctx, "c1", "", 9876, "gres/gpu", "manual override", true); err != nil {
		t.Fatalf("forced refund failed: %v", err)
	}
	acct, _ = fake.GetAccount("c1", "acct1")
	if acct.TRESLimits["gres/gpu"] != "6480" {
		t.Fatalf("gpuLimit after forced refund = %s, want 6480", acct.TRESLimits["gres/gpu"])
	}
}

func TestSbatchGRESParsingAndGPUEstimate(t *testing.T) {
	t.Parallel()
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
	svc, _, _ := newFakeService()
	est, err := svc.EstimateScript(context.Background(), tmp, "", "gres/gpu")
	if err != nil || est.Hours != 6 {
		t.Fatalf("EstimateScript = %+v, %v; want 6", est, err)
	}
}

func TestConcurrentAuditWrites(t *testing.T) {
	t.Parallel()
	auditPath := filepath.Join(t.TempDir(), "concurrent.jsonl")
	ledger := &FileAuditLedger{Path: auditPath}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := ledger.Record(AuditEntry{
				Op:         "deposit",
				Cluster:    "c1",
				Account:    "acct1",
				TRES:       "cpu",
				DeltaHours: int64(id + 1),
			}); err != nil {
				t.Errorf("Record %d: %v", id, err)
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

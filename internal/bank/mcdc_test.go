package bank

import (
	"context"
	"strings"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

// TestMCDC_SafeAdd covers D1: left < 0 || right < 0
func TestMCDC_SafeAdd(t *testing.T) {
	t.Parallel()
	if _, err := SafeAdd(-1, 5); err == nil {
		t.Error("expected error for left < 0")
	}
	if _, err := SafeAdd(5, -1); err == nil {
		t.Error("expected error for right < 0")
	}
	if got, err := SafeAdd(5, 7); err != nil || got != 12 {
		t.Errorf("SafeAdd(5,7) = %d, %v", got, err)
	}
}

// TestMCDC_EstimateCPUHours covers D3 (nodes<=0 && ntasks<=0) and D4 (nodes>0 && ntasks>0)
// plus overflow checks.
func TestMCDC_EstimateCPUHours(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.NodeCPUs[""] = []int64{8}
	ctx := context.Background()

	// D3: (T, T) -> error
	if _, err := svc.EstimateCPUHours(ctx, EstimateRequest{CPUsPerTask: 4, Hours: 2}); err == nil {
		t.Error("expected error when both nodes and ntasks are 0")
	}
	// D3: (T, F) -> ok (ntasks only)
	if res, err := svc.EstimateCPUHours(ctx, EstimateRequest{Tasks: 4, CPUsPerTask: 2, Hours: 3}); err != nil || res.Hours != 24 {
		t.Errorf("got %+v, %v; want 24", res, err)
	}
	// D3: (F, T) -> ok (nodes only)
	if res, err := svc.EstimateCPUHours(ctx, EstimateRequest{Nodes: 2, CPUsPerTask: 4, Hours: 3}); err != nil || res.Hours != 24 {
		t.Errorf("got %+v, %v; want 24", res, err)
	}
	// D4: (T, T) -> error (both nodes and ntasks > 0)
	if _, err := svc.EstimateCPUHours(ctx, EstimateRequest{Nodes: 2, Tasks: 4, Hours: 1}); err == nil {
		t.Error("expected error when both nodes and ntasks > 0")
	}
	// Overflow protection
	if _, err := svc.EstimateCPUHours(ctx, EstimateRequest{Tasks: MaxInt, CPUsPerTask: 2, Hours: 1}); err == nil {
		t.Error("expected overflow error for ntasks*cores")
	}
	if _, err := svc.EstimateCPUHours(ctx, EstimateRequest{Nodes: MaxInt, CPUsPerTask: 2, Hours: 1}); err == nil {
		t.Error("expected overflow error for nodes*cores")
	}
}

// TestMCDC_ParseSbatch covers D5 (#SBATCH prefix/len/space-or-tab) and D6 (blank/comment/body)
// plus unknown boolean flags preceding known flags.
func TestMCDC_ParseSbatch(t *testing.T) {
	t.Parallel()
	script := "#!/bin/bash\n" +
		"#OTHER -t 99:00:00\n" +
		"#SBATCH\n" +
		"#SBATCHX -t 88:00:00\n" +
		"#SBATCH --exclusive -t 02:00:00\n" +
		"#SBATCH\t-v -n 4 -A myacct\n" +
		"   \n" +
		"# regular comment\n" +
		"echo body\n" +
		"#SBATCH -n 999\n"

	d, err := ParseSbatch(strings.NewReader(script))
	if err != nil {
		t.Fatalf("ParseSbatch error: %v", err)
	}
	if d.Walltime != "02:00:00" || d.Tasks != "4" || d.Account != "myacct" {
		t.Fatalf("unexpected directives: %+v", d)
	}
}

// TestMCDC_ParseLimitField covers D8: field == "" || field == "-1"
func TestMCDC_ParseLimitField(t *testing.T) {
	t.Parallel()
	if lim, err := ParseLimitField("", "CPU limit"); err != nil || lim.Set {
		t.Errorf("empty field: set=%v err=%v", lim.Set, err)
	}
	if lim, err := ParseLimitField("-1", "CPU limit"); err != nil || lim.Set {
		t.Errorf("-1 field: set=%v err=%v", lim.Set, err)
	}
	if lim, err := ParseLimitField("120", "CPU limit"); err != nil || !lim.Set || lim.Mins != 120 {
		t.Errorf("120 field: lim=%+v err=%v", lim, err)
	}
}

// TestMCDC_AssociationAndShareFiltering covers D7 and D9
func TestMCDC_AssociationAndShareFiltering(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:        "acct",
		ParentName:  "root",
		AssocID:     42,
		CPULimit:    "600",
		TRESLimits:  map[string]string{"gres/gpu": "120"},
		TRESRawMins: map[string]int64{"gres/gpu": 10},
		TRESRunMins: map[string]int64{"gres/gpu": 5},
	})

	rec, err := svc.readAccountRecord(context.Background(), "c1", "acct")
	if err != nil {
		t.Fatalf("readAccountRecord failed: %v", err)
	}
	if rec.AssocID != 42 {
		t.Fatalf("AssocID = %d, want 42", rec.AssocID)
	}

	st, err := svc.readTRESShareState(context.Background(), "c1", rec, TRESGPU)
	if err != nil {
		t.Fatalf("readTRESShareState failed: %v", err)
	}
	if !st.LimitSet || st.Limit != 120 || st.Used != 10 || st.Run != 5 || st.Committed != 17 {
		t.Fatalf("unexpected tresShareState: %+v", st)
	}
}

// TestMCDC_BalanceStatementConflicts covers D11 (!showAllUsers && showAllAccs) and -b conflicts
func TestMCDC_BalanceStatementConflicts(t *testing.T) {
	t.Parallel()
	svc, _, _ := newFakeService()
	ctx := context.Background()

	cases := []struct {
		name string
		opts StatementOptions
	}{
		{"-U and -A", StatementOptions{Cluster: "c1", UserOnly: true, All: true}},
		{"-b and -a", StatementOptions{Cluster: "c1", RawAccount: "a1", Account: "a2"}},
		{"-b and -A", StatementOptions{Cluster: "c1", RawAccount: "a1", All: true}},
		{"-b and -s", StatementOptions{Cluster: "c1", RawAccount: "a1", StartDate: "2026-01-01"}},
		{"bad date", StatementOptions{Cluster: "c1", StartDate: "not-a-date"}},
	}
	for _, tc := range cases {
		if _, err := svc.BalanceStatement(ctx, tc.opts); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}

// TestMCDC_ClusterCPUPerNode covers D12 (!found || (min && n < best) || (!min && n > best))
func TestMCDC_ClusterCPUPerNode(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.NodeCPUs["c1"] = []int64{32, 16, 64, 8}

	maxVal, err := svc.ClusterCPUPerNode(context.Background(), "c1", false)
	if err != nil || maxVal != 64 {
		t.Errorf("max = %d, %v; want 64", maxVal, err)
	}
	minVal, err := svc.ClusterCPUPerNode(context.Background(), "c1", true)
	if err != nil || minVal != 8 {
		t.Errorf("min = %d, %v; want 8", minVal, err)
	}
}

// TestMCDC_RequireFlag verifies empty and invalid identifiers are rejected.
func TestMCDC_RequireFlag(t *testing.T) {
	t.Parallel()
	if err := requireFlag("", "cluster"); err == nil {
		t.Error("expected error for empty")
	}
	if err := requireFlag("-evil", "cluster"); err == nil {
		t.Error("expected error for leading dash")
	}
	if err := requireFlag("c1", "cluster"); err != nil {
		t.Errorf("unexpected error for valid value: %v", err)
	}
}

// TestMCDC_ValidateIdentifierControlChars verifies control chars are rejected
func TestMCDC_ValidateIdentifierControlChars(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"acct\x00name", "acct\x1bname", "acct\x7fname"} {
		if err := ValidateIdentifier(bad, "account"); err == nil {
			t.Errorf("ValidateIdentifier(%q) expected error", bad)
		}
	}
}

// TestMCDC_ParseSlurmTimeOverflow verifies int64 overflow is rejected cleanly
func TestMCDC_ParseSlurmTimeOverflow(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"999999999999999-00:00:00",
		"9223372036854775807",
		"9223372036854775807:00:00",
	} {
		if _, err := ParseSlurmTimeToHours(bad); err == nil {
			t.Errorf("ParseSlurmTimeToHours(%q) expected overflow error", bad)
		}
	}
}

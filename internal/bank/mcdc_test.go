package bank

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

// TestMCDC_SafeAdd covers D1: left < 0 || right < 0
func TestMCDC_SafeAdd(t *testing.T) {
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
	stubCPUs := func() (int64, error) { return 8, nil }

	// D3: (T, T) -> error
	if _, _, err := EstimateCPUHours(0, 0, 4, 2, stubCPUs); err == nil {
		t.Error("expected error when both nodes and ntasks are 0")
	}
	// D3: (T, F) -> ok (ntasks only)
	if got, _, err := EstimateCPUHours(0, 4, 2, 3, stubCPUs); err != nil || got != 24 {
		t.Errorf("got %d, %v; want 24", got, err)
	}
	// D3: (F, T) -> ok (nodes only)
	if got, _, err := EstimateCPUHours(2, 0, 4, 3, stubCPUs); err != nil || got != 24 {
		t.Errorf("got %d, %v; want 24", got, err)
	}
	// D4: (T, T) -> error (both nodes and ntasks > 0)
	if _, _, err := EstimateCPUHours(2, 4, 0, 1, stubCPUs); err == nil {
		t.Error("expected error when both nodes and ntasks > 0")
	}
	// Overflow protection
	if _, _, err := EstimateCPUHours(0, MaxInt, 2, 1, stubCPUs); err == nil {
		t.Error("expected overflow error for ntasks*cores")
	}
	if _, _, err := EstimateCPUHours(MaxInt, 0, 2, 1, stubCPUs); err == nil {
		t.Error("expected overflow error for nodes*cores")
	}
}

// TestMCDC_ParseSbatch covers D5 (#SBATCH prefix/len/space-or-tab) and D6 (blank/comment/body)
// plus unknown boolean flags preceding known flags.
func TestMCDC_ParseSbatch(t *testing.T) {
	// D5: space vs tab vs non-whitespace vs exact len 7 vs other comment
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

// TestMCDC_ParseCPULimit covers D8: field == "" || field == "-1"
func TestMCDC_ParseCPULimit(t *testing.T) {
	if _, set, err := parseCPULimit(""); err != nil || set {
		t.Errorf("empty field: set=%v err=%v", set, err)
	}
	if _, set, err := parseCPULimit("-1"); err != nil || set {
		t.Errorf("-1 field: set=%v err=%v", set, err)
	}
	if v, set, err := parseCPULimit("120"); err != nil || !set || v != 120 {
		t.Errorf("120 field: v=%d set=%v err=%v", v, set, err)
	}
}

// TestMCDC_AssociationAndShareFiltering covers D7 and D9
func TestMCDC_AssociationAndShareFiltering(t *testing.T) {
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				switch name {
				case "sacctmgr":
					return "short|line\n" +
						"acct|alice||root|10|60|gres/gpu=60\n" +
						"acct||gpu-part|root|11|60|gres/gpu=60\n" +
						"acct|||root|42|600|gres/gpu=120\n", nil
				case "sshare":
					return "CLUSTER: c1\n" +
						"43||gres/gpu=999|gres/gpu=10|gres/gpu=5\n" +
						"42|alice|gres/gpu=120|gres/gpu=10|gres/gpu=5\n" +
						"42||gres/gpu=120|gres/gpu=10|gres/gpu=5\n", nil
				}
				return "", nil
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
		},
	}

	rec, err := svc.readAccountRecord(context.Background(), "c1", "acct")
	if err != nil {
		t.Fatalf("readAccountRecord failed: %v", err)
	}
	if rec.AssocID != 42 {
		t.Fatalf("AssocID = %d, want 42", rec.AssocID)
	}

	st, err := svc.readTRESShareState(context.Background(), "c1", rec, "gres/gpu")
	if err != nil {
		t.Fatalf("readGPUShareState failed: %v", err)
	}
	if !st.LimitSet || st.Limit != 120 || st.Used != 10 || st.Run != 5 || st.Committed != 17 {
		t.Fatalf("unexpected gpuShareState: %+v", st)
	}
}

// TestMCDC_BalanceStatementConflicts covers D11 (!showAllUsers && showAllAccs) and -b conflicts
func TestMCDC_BalanceStatementConflicts(t *testing.T) {
	svc := &Service{Slurm: &slurm.Client{Runner: &fakeRunner{fn: func(string, []string) (string, error) { return "", nil }}}}
	var buf bytes.Buffer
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
		if err := svc.BalanceStatement(ctx, tc.opts, &buf); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}

// TestMCDC_ClusterCPUPerNode covers D12 (!found || (min && n < best) || (!min && n > best))
func TestMCDC_ClusterCPUPerNode(t *testing.T) {
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(string, []string) (string, error) {
				return "CLUSTER: c1\n32 batch\n16+ debug\n64 highmem\n8+ low\n", nil
			}},
			Sinfo: "sinfo",
		},
	}
	maxVal, err := svc.ClusterCPUPerNode(context.Background(), "c1", false)
	if err != nil || maxVal != 64 {
		t.Errorf("max = %d, %v; want 64", maxVal, err)
	}
	minVal, err := svc.ClusterCPUPerNode(context.Background(), "c1", true)
	if err != nil || minVal != 8 {
		t.Errorf("min = %d, %v; want 8", minVal, err)
	}
}

// TestMCDC_RequireFlag covers D13 (val == "" || val == "null")
func TestMCDC_RequireFlag(t *testing.T) {
	if err := requireFlag("", "cluster"); err == nil {
		t.Error("expected error for empty")
	}
	if err := requireFlag("null", "cluster"); err == nil {
		t.Error("expected error for null")
	}
	if err := requireFlag("c1", "cluster"); err != nil {
		t.Errorf("unexpected error for valid value: %v", err)
	}
}

// TestMCDC_ValidateIdentifierControlChars verifies control chars are rejected
func TestMCDC_ValidateIdentifierControlChars(t *testing.T) {
	for _, bad := range []string{"acct\x00name", "acct\x1bname", "acct\x7fname"} {
		if err := ValidateIdentifier(bad, "account"); err == nil {
			t.Errorf("ValidateIdentifier(%q) expected error", bad)
		}
	}
}

// TestMCDC_ParseSlurmTimeOverflow verifies int64 overflow is rejected cleanly
func TestMCDC_ParseSlurmTimeOverflow(t *testing.T) {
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

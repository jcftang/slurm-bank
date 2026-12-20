package bank

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

func TestPosixCksumMatchesSystemBinary(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cksum"); err != nil {
		t.Skip("system cksum not available")
	}
	inputs := []string{
		"",
		"tcluster|gpuacct",
		"mycluster|myacct",
		"sbankci|ci-bank",
		"cluster-1|proj_with.dots-and-dashes",
	}
	for _, in := range inputs {
		cmd := exec.Command("cksum")
		cmd.Stdin = strings.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("cksum failed: %v", err)
		}
		fields := strings.Fields(string(out))
		want := fields[0]
		got := fmt.Sprintf("%d", posixCksum([]byte(in)))
		if got != want {
			t.Errorf("posixCksum(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestLockFilenameCaseInsensitive(t *testing.T) {
	t.Parallel()
	a := LockFilename("MyCluster", "MyAcct")
	b := LockFilename("mycluster", "myacct")
	if a != b {
		t.Fatalf("expected identical lock filenames, got %q vs %q", a, b)
	}
}

func TestAcquireAccountLockContention(t *testing.T) {
	t.Parallel()
	locker := &FileLocker{Dir: t.TempDir()}
	r1, err := locker.Lock("MyCluster", "MyAcct")
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	defer r1()

	if _, err := locker.Lock("mycluster", "myacct"); err == nil {
		t.Fatalf("expected contention on second lock")
	}
	r1()

	r2, err := locker.Lock("mycluster", "myacct")
	if err != nil {
		t.Fatalf("lock after release failed: %v", err)
	}
	r2()
}

func TestParseSlurmTimeToHours(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want int64
	}{
		{"4-00:00:00", 96},
		{"2-03:15", 51},
		{"2-03", 51},
		{"03:01:00", 3},
		{"61:00", 1},
		{"60", 1},
		{"1", 1},
		{"00:29:59", 1},
		{"01:30:00", 2},
	}
	for _, tc := range cases {
		got, err := ParseSlurmTimeToHours(tc.in)
		if err != nil {
			t.Errorf("ParseSlurmTimeToHours(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ParseSlurmTimeToHours(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if _, err := ParseSlurmTimeToHours("notatime"); err == nil {
		t.Errorf("expected error for invalid time")
	}
}

func TestParseHoursAndOverflow(t *testing.T) {
	t.Parallel()
	if _, m, err := ParseHours("153722867280912930"); err != nil || m != 9223372036854775800 {
		t.Fatalf("exact MaxHours failed: m=%d err=%v", m, err)
	}
	bad := []string{"", "0", "010", "08", "-1", "abc", "153722867280912931", "9223372036854775807"}
	for _, s := range bad {
		if _, _, err := ParseHours(s); err == nil {
			t.Errorf("ParseHours(%q) expected error", s)
		}
	}
	if v, err := ParseUint("08", "test"); err != nil || v != 8 {
		t.Errorf("ParseUint(08) = %d, %v", v, err)
	}
	if v, err := ParseUint("00", "test"); err != nil || v != 0 {
		t.Errorf("ParseUint(00) = %d, %v", v, err)
	}
	if _, err := ParseUint("9223372036854775808", "test"); err == nil {
		t.Errorf("ParseUint(MaxInt+1) expected error")
	}
	if _, err := SafeAdd(MaxInt, 1); err == nil {
		t.Errorf("SafeAdd overflow expected error")
	}
}

func TestParseSbatch(t *testing.T) {
	t.Parallel()
	script := "#!/bin/bash\n" +
		"#SBATCH --time=02:00:00 # walltime comment\n" +
		"#SBATCH   --ntasks=4    # tasks comment\n" +
		"#SBATCH --cpus-per-task=2 # cpus comment\n" +
		"#SBATCH --account=\"testacct\" # account comment\n" +
		"\n" +
		"echo body starts\n" +
		"#SBATCH -n 999\n"
	d, err := ParseSbatch(strings.NewReader(script))
	if err != nil {
		t.Fatalf("ParseSbatch error: %v", err)
	}
	if d.Walltime != "02:00:00" || d.Tasks != "4" || d.CPUs != "2" || d.Account != "testacct" {
		t.Fatalf("unexpected directives: %+v", d)
	}
}

func newFakeService() (*Service, *slurm.FakeSlurm, *MemoryAuditLedger) {
	fake := slurm.NewFakeSlurm()
	audit := NewMemoryAuditLedger()
	svc := &Service{
		Backend: fake,
		Locker:  NewMemoryLocker(),
		Audit:   audit,
	}
	return svc, fake, audit
}

func TestDepositAndDeductGPU(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.Configs["tcluster"] = slurm.Config{
		ClusterName:              "tcluster",
		PriorityType:             "priority/multifactor",
		AccountingStorageTRES:    []string{"gres/gpu", "cpu"},
		AccountingStorageEnforce: []string{"safe"},
	}
	fake.ClusterTRESMap["tcluster"] = "billing=1,cpu=64,gres/gpu=4"
	fake.AddAccount("tcluster", &slurm.FakeAccount{
		Name:        "gpuacct",
		ParentName:  "root",
		AssocID:     42,
		CPULimit:    "6000",
		TRESRawMins: map[string]int64{"gres/gpu": 600},
		TRESRunMins: map[string]int64{"gres/gpu": 300},
	})

	ctx := context.Background()
	// First deposit initializes: 600 used + 300 run + 2 safety + 600 deposit = 1502
	if err := svc.Deposit(ctx, "tcluster", "gpuacct", "10", "gres/gpu", ""); err != nil {
		t.Fatalf("first GPU deposit failed: %v", err)
	}
	acct, _ := fake.GetAccount("tcluster", "gpuacct")
	if acct.TRESLimits["gres/gpu"] != "1502" {
		t.Fatalf("gpuLimit = %s, want 1502", acct.TRESLimits["gres/gpu"])
	}

	// Deduct 5 hours (300 min) -> 1202 (still >= 902 committed)
	if err := svc.Deduct(ctx, "tcluster", "gpuacct", "5", "gres/gpu", ""); err != nil {
		t.Fatalf("GPU deduct failed: %v", err)
	}
	acct, _ = fake.GetAccount("tcluster", "gpuacct")
	if acct.TRESLimits["gres/gpu"] != "1202" {
		t.Fatalf("gpuLimit = %s, want 1202", acct.TRESLimits["gres/gpu"])
	}

	// Deduct 6 hours (360 min) -> exceeds 300 withdrawable, must fail
	if err := svc.Deduct(ctx, "tcluster", "gpuacct", "6", "gres/gpu", ""); err == nil {
		t.Fatalf("expected GPU over-deduct to fail")
	}
	acct, _ = fake.GetAccount("tcluster", "gpuacct")
	if acct.TRESLimits["gres/gpu"] != "1202" {
		t.Fatalf("failed deduct mutated gpuLimit to %s", acct.TRESLimits["gres/gpu"])
	}
}

func TestBalanceStatementAndCPUHrs(t *testing.T) {
	t.Parallel()
	svc, fake, _ := newFakeService()
	fake.AddAccount("localcluster", &slurm.FakeAccount{
		Name:       "project-a",
		ParentName: "root",
		AssocID:    1,
		CPULimit:   "6000",
		CPURawMins: 600,
		Users: map[string]slurm.FakeUserUsage{
			"alice": {CPURawMins: 120},
			"bob":   {CPURawMins: 60},
		},
	})
	fake.Cores["localcluster"] = []slurm.ClusterCores{{Cluster: "localcluster", Cores: 32}}

	rep, err := svc.BalanceStatement(context.Background(), StatementOptions{
		Cluster:    "localcluster",
		RawAccount: "project-a",
	})
	if err != nil {
		t.Fatalf("BalanceStatement -b failed: %v", err)
	}
	var buf bytes.Buffer
	if err := FormatBalanceReport(rep, "text", &buf); err != nil {
		t.Fatalf("FormatBalanceReport: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "90" {
		t.Fatalf("raw balance = %q, want 90", buf.String())
	}

	rows, err := svc.ClusterCapacity(context.Background(), "localcluster", "", "day")
	if err != nil {
		t.Fatalf("ClusterCapacity failed: %v", err)
	}
	buf.Reset()
	if err := FormatClusterCapacity(rows, "hours", "text", &buf); err != nil {
		t.Fatalf("FormatClusterCapacity failed: %v", err)
	}
	if !strings.Contains(buf.String(), "768 hrs") {
		t.Fatalf("unexpected ClusterCapacity output: %q", buf.String())
	}
}

func BenchmarkParseSlurmTimeToHours(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_, _ = ParseSlurmTimeToHours("4-12:30:15")
	}
}

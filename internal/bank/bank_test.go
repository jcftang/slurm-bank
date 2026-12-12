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
	a := LockFilename("MyCluster", "MyAcct")
	b := LockFilename("mycluster", "myacct")
	if a != b {
		t.Fatalf("expected identical lock filenames, got %q vs %q", a, b)
	}
}

func TestAcquireAccountLockContention(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	l1, err := AcquireAccountLock("MyCluster", "MyAcct")
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	defer l1.Release()

	if _, err := AcquireAccountLock("mycluster", "myacct"); err == nil {
		t.Fatalf("expected contention on second lock")
	}
	l1.Release()

	l2, err := AcquireAccountLock("mycluster", "myacct")
	if err != nil {
		t.Fatalf("lock after release failed: %v", err)
	}
	l2.Release()
}

func TestParseSlurmTimeToHours(t *testing.T) {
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

// fakeRunner is an in-memory Slurm command mock for fast hermetic tests.
type fakeRunner struct {
	fn func(name string, args []string) (string, error)
}

func (f *fakeRunner) LookPath(file string) (string, error) { return "/usr/bin/" + file, nil }
func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	out, err := f.fn(name, args)
	return []byte(out), nil, err
}

func TestDepositAndDeductGPU(t *testing.T) {
	t.Setenv("SLURMBANK_LOCK_DIR", t.TempDir())
	gpuLimit := "unset"
	used := "600"
	run := "300"

	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacctmgr":
					if strings.Contains(joined, "list associations") {
						gf := ""
						if gpuLimit != "unset" {
							gf = "gres/gpu=" + gpuLimit
						}
						return fmt.Sprintf("gpuacct|||root|42|6000|%s\n", gf), nil
					}
					if strings.Contains(joined, "list cluster") {
						return "tcluster|billing=1,cpu=64,gres/gpu=4\n", nil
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
					return "PriorityType = priority/multifactor\nAccountingStorageTRES = gres/gpu,cpu\nAccountingStorageEnforce = safe\n", nil
				case "sshare":
					lf := ""
					if gpuLimit != "unset" {
						lf = "gres/gpu=" + gpuLimit
					}
					return fmt.Sprintf("CLUSTER: tcluster\n42||%s|gres/gpu=%s|gres/gpu=%s\n", lf, used, run), nil
				}
				return "", fmt.Errorf("unexpected command: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Scontrol: "scontrol",
		},
	}

	ctx := context.Background()
	// First deposit initializes: 600 used + 300 run + 2 safety + 600 deposit = 1502
	if err := svc.Deposit(ctx, "tcluster", "gpuacct", "10", "gres/gpu"); err != nil {
		t.Fatalf("first GPU deposit failed: %v", err)
	}
	if gpuLimit != "1502" {
		t.Fatalf("gpuLimit = %s, want 1502", gpuLimit)
	}

	// Deduct 5 hours (300 min) -> 1202 (still >= 902 committed)
	if err := svc.Deduct(ctx, "tcluster", "gpuacct", "5", "gres/gpu"); err != nil {
		t.Fatalf("GPU deduct failed: %v", err)
	}
	if gpuLimit != "1202" {
		t.Fatalf("gpuLimit = %s, want 1202", gpuLimit)
	}

	// Deduct 6 hours (360 min) -> exceeds 300 withdrawable, must fail
	if err := svc.Deduct(ctx, "tcluster", "gpuacct", "6", "gres/gpu"); err == nil {
		t.Fatalf("expected GPU over-deduct to fail")
	}
	if gpuLimit != "1202" {
		t.Fatalf("failed deduct mutated gpuLimit to %s", gpuLimit)
	}
}

func TestBalanceStatementAndCPUHrs(t *testing.T) {
	svc := &Service{
		Slurm: &slurm.Client{
			Runner: &fakeRunner{fn: func(name string, args []string) (string, error) {
				joined := strings.Join(args, " ")
				switch name {
				case "sacctmgr":
					if strings.Contains(joined, "list association") {
						return "project-a||6000|\nproject-a|alice|120|\n", nil
					}
					if strings.Contains(joined, "list accounts withassoc") {
						return "project-a|alice|\nproject-a|bob|\n", nil
					}
				case "sshare":
					return "project-a||x|x|36000|\nproject-a|alice|x|x|7200|\nproject-a|bob|x|x|3600|\n", nil
				case "sinfo":
					return "0/0/0/32\n", nil
				}
				return "", fmt.Errorf("unexpected: %s %s", name, joined)
			}},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Sinfo:    "sinfo",
		},
	}

	var buf bytes.Buffer
	if err := svc.BalanceStatement(context.Background(), StatementOptions{
		Cluster:    "localcluster",
		RawAccount: "project-a",
	}, &buf); err != nil {
		t.Fatalf("BalanceStatement -b failed: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "90" {
		t.Fatalf("raw balance = %q, want 90", buf.String())
	}

	buf.Reset()
	if err := svc.ClusterCPUHrs(context.Background(), "localcluster", "", "day", "hours", &buf); err != nil {
		t.Fatalf("ClusterCPUHrs failed: %v", err)
	}
	if !strings.Contains(buf.String(), "768 hrs") {
		t.Fatalf("unexpected ClusterCPUHrs output: %q", buf.String())
	}
}

func BenchmarkParseSlurmTimeToHours(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_, _ = ParseSlurmTimeToHours("4-12:30:15")
	}
}

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jcftang/slurm-bank/internal/bank"
	"github.com/jcftang/slurm-bank/internal/slurm"
)

func newTestService() *bank.Service {
	fake := slurm.NewFakeSlurm()
	fake.LocalClusterName = "c1"
	fake.NodeCPUs[""] = []int64{16, 32}
	fake.NodeCPUs["c1"] = []int64{16, 32}
	fake.Cores["c1"] = []slurm.ClusterCores{{Cluster: "c1", Cores: 32}}
	fake.Billing["c1"] = []slurm.BillingWeight{
		{Cluster: "c1", Partition: "gpu", Default: true, Spec: "CPU=1.0,GRES/gpu=4.0", Weights: map[string]float64{"cpu": 1.0, "gres/gpu": 4.0}},
	}
	fake.ClusterTRESMap["c1"] = "billing=100,cpu=64,gres/gpu=4,gres/gpu:a100=2,node=8"
	fake.Configs["c1"] = slurm.Config{
		ClusterName:              "c1",
		PriorityType:             "priority/multifactor",
		AccountingStorageTRES:    []string{"billing", "cpu", "gres/gpu", "gres/gpu:a100", "node"},
		AccountingStorageEnforce: []string{"safe"},
	}
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:       "acct-a",
		ParentName: "root",
		AssocID:    42,
		CPULimit:   "6000",
		TRESLimits: map[string]string{"gres/gpu": "600"},
		CPURawMins: 600,
		Users: map[string]slurm.FakeUserUsage{
			"alice": {CPURawMins: 120},
		},
		Coordinators: []string{"pi1"},
	})
	fake.AddAccount("c1", &slurm.FakeAccount{
		Name:       "acct-b",
		ParentName: "root",
		AssocID:    43,
		CPULimit:   "1200",
	})
	fake.Users["alice"] = slurm.UserRow{User: "alice", DefaultAccount: "acct-a", AdminLevel: "None"}
	fake.DefaultAccts["c1|alice"] = "acct-a"
	fake.DefaultAccts["alice"] = "acct-a"
	fake.Jobs["c1"] = map[int64]slurm.FakeJob{
		101: {Account: "acct-a", CPUTime: "02:00:00", AllocTRES: "cpu=2,gres/gpu=1", Elapsed: "01:00:00"},
	}

	return &bank.Service{
		Backend: fake,
		Locker:  bank.NewMemoryLocker(),
		Audit:   bank.NewMemoryAuditLedger(),
		Clock:   bank.NewFixedClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)),
		Host:    bank.NewStaticHostInfo("alice", "alice", "node01"),
	}
}

func runCLI(t *testing.T, svc *bank.Service, args ...string) (rc int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc = MainWithService(context.Background(), args, svc, &out, &errOut)
	return rc, out.String(), errOut.String()
}

func writeTempScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "job.sh")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

func TestCLIDispatchHelpAndErrors(t *testing.T) {
	t.Parallel()
	svc := newTestService()

	if rc, out, _ := runCLI(t, svc); rc != 1 || !strings.Contains(out, "Available commands are:") {
		t.Fatalf("empty args: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "unknowncmd"); rc != 1 || !strings.Contains(out, "Available commands are:") {
		t.Fatalf("unknown cmd: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "-d"); rc != 1 || !strings.Contains(out, "Available commands are:") {
		t.Fatalf("-d only: rc=%d out=%q", rc, out)
	}
	if rc, _, errOut := runCLI(t, svc, "--bogus"); rc != 1 || !strings.Contains(errOut, "unknown option: --bogus") {
		t.Fatalf("root bad flag: rc=%d err=%q", rc, errOut)
	}
	if rc, _, _ := runCLI(t, svc, "-h"); rc != 0 {
		t.Fatalf("root -h: rc=%d, want 0", rc)
	}

	// All subcommand help pages & unknown subactions
	for _, cmd := range []string{"version", "time", "deposit", "deduct", "transfer", "audit", "balance", "cluster", "project", "user", "submit", "refund"} {
		if rc, out, _ := runCLI(t, svc, cmd, "help"); rc != 0 || out == "" {
			t.Errorf("%s help: rc=%d out=%q", cmd, rc, out)
		}
		if rc, _, errOut := runCLI(t, svc, cmd, "nosuch"); rc != 1 || !strings.Contains(errOut, "Unknown subcommand: 'nosuch'") {
			t.Errorf("%s nosuch: rc=%d err=%q", cmd, rc, errOut)
		}
	}
	if rc, out, _ := runCLI(t, svc, "project", "coordinator", "nosuch"); rc != 1 || !strings.Contains(out, "usage: sbank project") {
		t.Errorf("coordinator nosuch: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "project", "coordinator", "help"); rc != 0 || !strings.Contains(out, "usage: sbank project") {
		t.Errorf("coordinator help: rc=%d out=%q", rc, out)
	}
}

func TestCLIDebugForwardingWithInjectedService(t *testing.T) {
	t.Parallel()
	svc := newTestService()
	if svc.Debug || svc.LogOut != nil {
		t.Fatalf("precondition: expected Debug=false, LogOut=nil")
	}

	rc, _, errOut := runCLI(t, svc, "-d", "deposit", "-c", "c1", "-a", "acct-a", "-t", "1")
	if rc != 0 {
		t.Fatalf("deposit -d rc=%d err=%q", rc, errOut)
	}
	if !strings.Contains(errOut, "DEBUG:") {
		t.Fatalf("expected DEBUG output when -d passed with svc != nil, got %q", errOut)
	}
	// Caller's svc must not be mutated.
	if svc.Debug || svc.LogOut != nil {
		t.Fatalf("caller svc was mutated: Debug=%v LogOut=%v", svc.Debug, svc.LogOut)
	}
}

func TestCLIUsageVsRuntimeErrorSeparation(t *testing.T) {
	t.Parallel()
	svc := newTestService()

	// Usage error (missing/invalid flag) dumps flag help to stderr.
	if rc, out, errOut := runCLI(t, svc, "deposit", "--bogus"); rc != 1 || out != "" || !strings.Contains(errOut, "USAGE: sbank deposit") {
		t.Fatalf("deposit --bogus: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "time", "calc"); rc != 1 || out != "" || !strings.Contains(errOut, "no time specified") || !strings.Contains(errOut, "USAGE: sbank time calc") {
		t.Fatalf("time calc missing -t: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "time", "estimatescript"); rc != 1 || out != "" || !strings.Contains(errOut, "USAGE: sbank time estimatescript") {
		t.Fatalf("estimatescript missing -s: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "refund", "job", "-j", "abc"); rc != 1 || out != "" || !strings.Contains(errOut, "USAGE: sbank refund job") {
		t.Fatalf("refund bad jobid: rc=%d out=%q err=%q", rc, out, errOut)
	}

	// Runtime/domain errors print only "error: ..." to stderr and never dump usage to stdout or stderr.
	runtimeCases := [][]string{
		{"deposit", "-c", "c1", "-a", "-evil", "-t", "1"},
		{"deposit", "-c", "c1", "-t", "1"}, // omitted -a defaults to "" (never "null")
		{"deduct", "-c", "c1", "-a", "acct-a", "-t", "0"},
		{"time", "calc", "-t", "notatime"},
		{"time", "estimate", "-N", "2", "-n", "4", "-t", "1"},
		{"balance", "statement", "-c", "c1", "-b", "missing"},
		{"transfer", "-c", "c1", "--from", "acct-a", "--to", "acct-a", "-t", "1"},
		{"project", "create", "-c", "c1", "-a", "-evil"},
		{"cluster", "create", "-c", "-evil"},
		{"user", "delete", "-c", "c1", "-u", "-evil"},
		{"refund", "job", "-c", "c1", "-j", "0"},
	}
	for _, args := range runtimeCases {
		rc, out, errOut := runCLI(t, svc, args...)
		if rc != 1 {
			t.Errorf("%v: rc=%d, want 1", args, rc)
		}
		if out != "" {
			t.Errorf("%v: unexpected stdout %q", args, out)
		}
		if !strings.HasPrefix(errOut, "error: ") {
			t.Errorf("%v: stderr %q does not start with 'error: '", args, errOut)
		}
		if strings.Contains(errOut, "USAGE:") || strings.Contains(errOut, "usage:") {
			t.Errorf("%v: runtime error unexpectedly dumped usage:\n%s", args, errOut)
		}
		if strings.Contains(errOut, "null is not") {
			t.Errorf("%v: leaked legacy 'null is not' sentinel: %q", args, errOut)
		}
	}
}

func TestCLIVersionAndTime(t *testing.T) {
	t.Parallel()
	svc := newTestService()

	if rc, out, _ := runCLI(t, svc, "version"); rc != 0 || strings.TrimSpace(out) != Version {
		t.Fatalf("version: rc=%d out=%q want=%q", rc, out, Version)
	}
	if rc, out, _ := runCLI(t, svc, "time", "calc", "-t", "4-00:00:00"); rc != 0 || strings.TrimSpace(out) != "96" {
		t.Fatalf("time calc: rc=%d out=%q", rc, out)
	}
	if rc, out, errOut := runCLI(t, svc, "time", "estimate", "-N", "2", "-t", "1"); rc != 0 || strings.TrimSpace(out) != "64" || !strings.Contains(errOut, "warn:") {
		t.Fatalf("time estimate discover: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "time", "estimate", "-h"); rc != 0 || !strings.Contains(errOut, "USAGE: sbank time estimate") {
		t.Fatalf("time estimate -h: rc=%d err=%q", rc, errOut)
	}

	script := writeTempScript(t, "#!/bin/bash\n#SBATCH -N 4\n#SBATCH -t 03:00:00\n#SBATCH --gres=gpu:a100:2\n#SBATCH -p gpu\n")
	if rc, out, _ := runCLI(t, svc, "time", "estimatescript", "-s", script, "-c", "c1", "-r", "gres/gpu:a100"); rc != 0 || strings.TrimSpace(out) != "24" {
		t.Fatalf("estimatescript gpu: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "time", "estimatescript", "-s", script, "-c", "c1", "-r", "gres/gpu:a100", "-v"); rc != 0 || !strings.Contains(out, "Requested hours = 24") {
		t.Fatalf("estimatescript -v: rc=%d out=%q", rc, out)
	}
	billScript := writeTempScript(t, "#!/bin/bash\n#SBATCH -n 4\n#SBATCH -c 2\n#SBATCH -t 02:00:00\n#SBATCH --gpus=2\n#SBATCH -p gpu\n")
	if rc, out, errOut := runCLI(t, svc, "time", "estimatescript", "-s", billScript, "-c", "c1", "-r", "billing"); rc != 0 || strings.TrimSpace(out) != "32" {
		t.Fatalf("estimatescript billing: rc=%d out=%q err=%q", rc, out, errOut)
	}
}

func TestCLIBankingTransferRefundAndAudit(t *testing.T) {
	t.Parallel()
	svc := newTestService()

	if rc, _, errOut := runCLI(t, svc, "deposit", "-c", "c1", "-a", "acct-a", "-t", "10", "--reason", "seed"); rc != 0 {
		t.Fatalf("deposit: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "deduct", "-c", "c1", "-a", "acct-a", "-t", "5", "--reason", "trim"); rc != 0 {
		t.Fatalf("deduct: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "transfer", "-c", "c1", "--from", "acct-a", "--to", "acct-b", "-t", "10", "--reason", "rebal"); rc != 0 {
		t.Fatalf("transfer: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "refund", "job", "-c", "c1", "-a", "acct-a", "-j", "101", "-r", "cpu", "--reason", "oops"); rc != 0 {
		t.Fatalf("refund: rc=%d err=%q", rc, errOut)
	}
	// Duplicate refund rejected without --force
	if rc, _, errOut := runCLI(t, svc, "refund", "job", "-c", "c1", "-a", "acct-a", "-j", "101", "-r", "cpu"); rc != 1 || !strings.Contains(errOut, "already refunded") {
		t.Fatalf("dup refund: rc=%d err=%q", rc, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "audit", "list", "-c", "c1", "-F", "json"); rc != 0 {
		t.Fatalf("audit json: rc=%d err=%q", rc, errOut)
	} else {
		var entries []bank.AuditEntry
		if err := json.Unmarshal([]byte(out), &entries); err != nil {
			t.Fatalf("invalid audit json: %v\n%s", err, out)
		}
		if len(entries) < 4 {
			t.Fatalf("expected >=4 audit entries, got %d", len(entries))
		}
	}
	if rc, out, _ := runCLI(t, svc, "audit", "list", "-n", "2", "-F", "csv"); rc != 0 || !strings.Contains(out, "ts,op,actor,host,cluster,account,tres") {
		t.Fatalf("audit csv: rc=%d out=%q", rc, out)
	}
	if rc, _, errOut := runCLI(t, svc, "audit", "list", "-F", "xml"); rc != 1 || !strings.Contains(errOut, "unsupported format") {
		t.Fatalf("audit bad format: rc=%d err=%q", rc, errOut)
	}
}

func TestCLIAuditSkippedLinesWarning(t *testing.T) {
	t.Parallel()
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	content := "{\"ts\":\"2026-06-01T00:00:00Z\",\"op\":\"deposit\",\"actor\":\"alice\",\"host\":\"n1\",\"cluster\":\"c1\",\"account\":\"acct-a\",\"tres\":\"cpu\",\"delta_hours\":5,\"before_mins\":0,\"after_mins\":300}\n" +
		"{not-valid-json\n"
	if err := os.WriteFile(auditPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write audit: %v", err)
	}
	svc := newTestService()
	svc.Audit = &bank.FileAuditLedger{Path: auditPath}

	rc, out, errOut := runCLI(t, svc, "audit", "list", "-F", "json")
	if rc != 0 {
		t.Fatalf("audit list rc=%d err=%q", rc, errOut)
	}
	if !strings.Contains(errOut, "warn: skipped 1 malformed or unparseable audit log line(s)") {
		t.Fatalf("expected skipped-lines warning, got %q", errOut)
	}
	var entries []bank.AuditEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("stdout must remain valid JSON despite skipped line: %v\n%s", err, out)
	}
	if len(entries) != 1 || entries[0].Op != "deposit" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestCLIBalanceClusterProjectUserAndSubmit(t *testing.T) {
	t.Parallel()
	svc := newTestService()
	fake := svc.Backend.(*slurm.FakeSlurm)

	// Balance statement / request / checkscript
	if rc, out, errOut := runCLI(t, svc, "balance", "statement", "-c", "c1", "-b", "acct-a"); rc != 0 || strings.TrimSpace(out) != "90" {
		t.Fatalf("balance -b: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "balance", "request", "-c", "c1", "-a", "acct-a", "-t", "50"); rc != 0 || strings.TrimSpace(out) != "40" {
		t.Fatalf("balance request ok: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "balance", "request", "-c", "c1", "-a", "acct-a", "-t", "200"); rc != 1 || strings.TrimSpace(out) != "-110" || !strings.Contains(errOut, "does not have enough time") {
		t.Fatalf("balance request short: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, _ := runCLI(t, svc, "balance", "request", "-c", "c1", "-a", "acct-a", "-t", "200", "-v"); rc != 1 || !strings.Contains(out, "job won't run successfully") {
		t.Fatalf("balance request -v short: rc=%d out=%q", rc, out)
	}

	script := writeTempScript(t, "#!/bin/bash\n#SBATCH -n 2\n#SBATCH -t 01:00:00\n#SBATCH -A acct-a\n")
	if rc, out, errOut := runCLI(t, svc, "balance", "checkscript", "-c", "c1", "-s", script); rc != 0 || strings.TrimSpace(out) != "88" {
		t.Fatalf("balance checkscript: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "submit", "-s", script); rc != 0 {
		t.Fatalf("submit: rc=%d out=%q err=%q", rc, out, errOut)
	}

	// Cluster commands (incl. cpuhrs text/json/csv via unified FormatClusterCapacity)
	if rc, out, _ := runCLI(t, svc, "cluster", "list"); rc != 0 || strings.TrimSpace(out) != "c1" {
		t.Fatalf("cluster list: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "cluster", "list", "-a", "-F", "json"); rc != 0 || !strings.Contains(out, `"c1"`) {
		t.Fatalf("cluster list -a json: rc=%d out=%q", rc, out)
	}
	if rc, out, _ := runCLI(t, svc, "cluster", "cpupernode", "-c", "c1"); rc != 0 || strings.TrimSpace(out) != "32" {
		t.Fatalf("cluster cpupernode: rc=%d out=%q", rc, out)
	}
	if rc, _, _ := runCLI(t, svc, "cluster", "create", "-c", "c2"); rc != 0 {
		t.Fatalf("cluster create failed")
	}
	if rc, _, _ := runCLI(t, svc, "cluster", "delete", "-c", "c2"); rc != 0 {
		t.Fatalf("cluster delete failed")
	}
	for _, tc := range []struct {
		fmt  string
		want string
	}{
		{"text", "Period = year"},
		{"json", `"period": "year"`},
		{"csv", "cluster,cores,period,hours,minutes,seconds"},
	} {
		if rc, out, errOut := runCLI(t, svc, "cluster", "cpuhrs", "-c", "c1", "-F", tc.fmt); rc != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("cluster cpuhrs -F %s: rc=%d out=%q err=%q", tc.fmt, rc, out, errOut)
		}
	}
	if rc, out, _ := runCLI(t, svc, "cluster", "weights", "-c", "c1", "-F", "json"); rc != 0 || !strings.Contains(out, "CPU=1.0,GRES/gpu=4.0") {
		t.Fatalf("cluster weights: rc=%d out=%q", rc, out)
	}

	// Project & coordinator commands (incl. useradd -s toggle from defBool:true to false)
	if rc, _, errOut := runCLI(t, svc, "project", "create", "-c", "c1", "-a", "proj-new", "--parent", "acct-a"); rc != 0 {
		t.Fatalf("project create: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "modify", "-c", "c1", "-a", "proj-new", "--maxjobs", "10"); rc != 0 {
		t.Fatalf("project modify: rc=%d err=%q", rc, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "project", "list", "-c", "c1", "-F", "json"); rc != 0 || !strings.Contains(out, "acct-a") {
		t.Fatalf("project list: rc=%d out=%q err=%q", rc, out, errOut)
	}
	fake.DefaultAccts["c1|bob"] = "orig-acct"
	if rc, _, errOut := runCLI(t, svc, "project", "useradd", "-c", "c1", "-a", "proj-new", "-u", "bob", "-s"); rc != 0 {
		t.Fatalf("project useradd -s: rc=%d err=%q", rc, errOut)
	}
	if got := fake.DefaultAccts["c1|bob"]; got != "orig-acct" {
		t.Fatalf("project useradd -s must NOT overwrite DefaultAccount, got %q", got)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "userdel", "-c", "c1", "-a", "proj-new", "-u", "bob"); rc != 0 {
		t.Fatalf("project userdel: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "suspend", "-c", "c1", "-a", "acct-a", "--reason", "hold"); rc != 0 {
		t.Fatalf("project suspend: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "resume", "-c", "c1", "-a", "acct-a", "--reason", "go"); rc != 0 {
		t.Fatalf("project resume: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "coordinator", "add", "-a", "acct-a", "-u", "pi2"); rc != 0 {
		t.Fatalf("coord add: rc=%d err=%q", rc, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "project", "coordinator", "list", "-a", "acct-a", "-F", "json"); rc != 0 || !strings.Contains(out, "pi2") {
		t.Fatalf("coord list: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "coordinator", "del", "-a", "acct-a", "-u", "pi2"); rc != 0 {
		t.Fatalf("coord del: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "expire", "-c", "c1", "-a", "acct-b", "-r", "cpu", "--reason", "done"); rc != 0 {
		t.Fatalf("project expire: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "project", "delete", "-c", "c1", "-a", "proj-new", "--parent", "acct-a"); rc != 0 {
		t.Fatalf("project delete: rc=%d err=%q", rc, errOut)
	}

	// User commands
	if rc, _, errOut := runCLI(t, svc, "user", "create", "-c", "c1", "-a", "acct-a", "-u", "carol"); rc != 0 {
		t.Fatalf("user create: rc=%d err=%q", rc, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "user", "modify", "-c", "c1", "-a", "acct-a", "-u", "carol", "--maxjobs", "5"); rc != 0 {
		t.Fatalf("user modify: rc=%d err=%q", rc, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "user", "list", "-c", "c1", "-F", "json"); rc != 0 || !strings.Contains(out, "alice") {
		t.Fatalf("user list: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, out, errOut := runCLI(t, svc, "user", "account", "-c", "c1", "-u", "alice"); rc != 0 || strings.TrimSpace(out) != "acct-a" {
		t.Fatalf("user account: rc=%d out=%q err=%q", rc, out, errOut)
	}
	if rc, _, errOut := runCLI(t, svc, "user", "delete", "-c", "c1", "-a", "acct-a", "-u", "carol"); rc != 0 {
		t.Fatalf("user delete: rc=%d err=%q", rc, errOut)
	}
}

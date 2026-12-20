package bank

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFileLockerContentionAndMultiAccount(t *testing.T) {
	t.Parallel()
	locker := &FileLocker{Dir: t.TempDir()}

	releaseA, err := locker.Lock("Cluster1", "beta", "alpha", "ALPHA")
	if err != nil {
		t.Fatalf("initial multi-lock failed: %v", err)
	}
	// Idempotent release guard tested after assertions.
	defer releaseA()

	if _, err := locker.Lock("cluster1", "alpha"); err == nil || !strings.Contains(err.Error(), "another sbank deposit/deduct operation") {
		t.Fatalf("expected contention on alpha, got: %v", err)
	}
	if _, err := locker.Lock("cluster1", "gamma", "BETA"); err == nil || !strings.Contains(err.Error(), "another sbank deposit/deduct operation") {
		t.Fatalf("expected contention on beta during multi-lock, got: %v", err)
	}
	// Failed multi-lock must not have leaked the lock on gamma.
	releaseGamma, err := locker.Lock("cluster1", "gamma")
	if err != nil {
		t.Fatalf("gamma should remain free after failed multi-lock: %v", err)
	}
	releaseGamma()

	releaseA()
	releaseA() // idempotent

	releaseAfter, err := locker.Lock("cluster1", "alpha", "beta")
	if err != nil {
		t.Fatalf("re-acquire after release failed: %v", err)
	}
	releaseAfter()
}

func TestFileLockerEmptyAccountsNoop(t *testing.T) {
	t.Parallel()
	locker := &FileLocker{Dir: filepath.Join(t.TempDir(), "unused")}
	release, err := locker.Lock("c1")
	if err != nil {
		t.Fatalf("empty Lock failed: %v", err)
	}
	release()
}

func TestMemoryLockerContentionAndConcurrency(t *testing.T) {
	t.Parallel()
	locker := NewMemoryLocker()

	rel, err := locker.Lock("MyCluster", "ZAcct", "aAcct", "AACCT")
	if err != nil {
		t.Fatalf("initial lock failed: %v", err)
	}
	if _, err := locker.Lock("mycluster", "aacct"); err == nil || !strings.Contains(err.Error(), "another sbank deposit/deduct operation") {
		t.Fatalf("expected contention on aacct, got: %v", err)
	}
	// Partial conflict must not hold "freeacct".
	if _, err := locker.Lock("mycluster", "freeacct", "zacct"); err == nil {
		t.Fatalf("expected contention on zacct")
	}
	relFree, err := locker.Lock("mycluster", "freeacct")
	if err != nil {
		t.Fatalf("freeacct should remain unlocked after rejected multi-lock: %v", err)
	}
	relFree()

	rel()
	rel() // idempotent

	var wg sync.WaitGroup
	var winners int
	var mu sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := locker.Lock("c1", "acct1")
			if err == nil {
				mu.Lock()
				winners++
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				r()
			}
		}()
	}
	wg.Wait()
	if winners == 0 {
		t.Fatalf("expected at least one concurrent lock winner")
	}
}

func TestFileAuditLedgerFailClosedRefundAndSkippedLines(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	auditPath := filepath.Join(tmp, "audit.jsonl")

	fixed := time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC)
	ledger := &FileAuditLedger{
		Path:  auditPath,
		Clock: NewFixedClock(fixed),
		Host:  NewStaticHostInfo("os-actor", "env-user", "node01"),
	}

	if err := ledger.VerifyWritable(); err != nil {
		t.Fatalf("VerifyWritable: %v", err)
	}
	if err := ledger.Record(AuditEntry{
		Op: "refund", Cluster: "c1", Account: "acct1", TRES: "cpu", JobID: 77, DeltaHours: 4,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// Verify compact JSONL (no spaces after colons) and injected Clock/HostInfo.Actor.
	rawBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	line := strings.TrimSpace(string(rawBytes))
	for _, want := range []string{
		`"ts":"2026-05-01T12:30:00Z"`,
		`"actor":"os-actor"`,
		`"host":"node01"`,
		`"op":"refund"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("missing %s in compact JSONL: %s", want, line)
		}
	}

	// FindRefund finds valid prior refund.
	ts, err := ledger.FindRefund("C1", 77, "cpu")
	if err != nil || ts != "2026-05-01T12:30:00Z" {
		t.Fatalf("FindRefund = (%q, %v), want 2026-05-01T12:30:00Z", ts, err)
	}

	// Append a malformed line and a valid entry with an unparseable timestamp.
	f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, err = f.WriteString("{not valid json\n" +
		`{"ts":"not-rfc3339","op":"deposit","actor":"a","host":"h","cluster":"c1","account":"acct1","tres":"cpu","delta_hours":1}` + "\n")
	if err != nil {
		_ = f.Close()
		t.Fatalf("append corrupt lines: %v", err)
	}
	_ = f.Close()

	// FindRefund must fail closed with the offending line number.
	if _, err := ledger.FindRefund("c1", 999, "cpu"); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("expected FindRefund fail-closed error citing line 2, got: %v", err)
	}

	// Query without date bounds skips only the malformed JSONL line (1).
	res, err := ledger.Query(AuditFilter{Cluster: "c1"})
	if err != nil {
		t.Fatalf("Query without dates: %v", err)
	}
	if len(res.Entries) != 2 || res.SkippedLines != 1 {
		t.Fatalf("Query(no dates) = (len=%d, skipped=%d), want (2, 1)", len(res.Entries), res.SkippedLines)
	}

	// Query with date bounds skips malformed JSONL + unparseable timestamp (2).
	resDated, err := ledger.Query(AuditFilter{Cluster: "c1", StartDate: "2026-05-01", EndDate: "2026-05-02"})
	if err != nil {
		t.Fatalf("Query with dates: %v", err)
	}
	if len(resDated.Entries) != 1 || resDated.SkippedLines != 2 {
		t.Fatalf("Query(dated) = (len=%d, skipped=%d), want (1, 2)", len(resDated.Entries), resDated.SkippedLines)
	}
}

func TestFileAuditLedgerDisabledAndUnwritable(t *testing.T) {
	t.Parallel()

	disabled := &FileAuditLedger{Path: "   "}
	if err := disabled.VerifyWritable(); err != nil {
		t.Fatalf("disabled VerifyWritable should be no-op, got: %v", err)
	}
	if err := disabled.Record(AuditEntry{Op: "deposit"}); err != nil {
		t.Fatalf("disabled Record should be no-op, got: %v", err)
	}
	if ts, err := disabled.FindRefund("c1", 1, "cpu"); err != nil || ts != "" {
		t.Fatalf("disabled FindRefund = (%q, %v), want empty nil", ts, err)
	}
	if _, err := disabled.Query(AuditFilter{}); err == nil || !strings.Contains(err.Error(), "SLURMBANK_AUDIT_LOG is not set") {
		t.Fatalf("disabled Query expected unset error, got: %v", err)
	}

	// Unwritable path (existing directory passed as log file) fails closed.
	unwritable := &FileAuditLedger{Path: t.TempDir()}
	if err := unwritable.VerifyWritable(); err == nil {
		t.Fatalf("expected VerifyWritable to fail closed for directory path")
	}
}

func TestMemoryAuditLedger(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	ledger := NewMemoryAuditLedger()
	ledger.Clock = NewFixedClock(fixed)
	ledger.Host = NewStaticHostInfo("audit-actor", "cli-user", "host-a")

	if err := ledger.VerifyWritable(); err != nil {
		t.Fatalf("VerifyWritable: %v", err)
	}
	if err := ledger.Record(AuditEntry{Op: "refund", Cluster: "c1", Account: "a1", TRES: "gres/gpu", JobID: 42, DeltaHours: 3}); err != nil {
		t.Fatalf("Record 1: %v", err)
	}
	if err := ledger.Record(AuditEntry{Timestamp: "bad-ts", Op: "deposit", Cluster: "c1", Account: "a1", TRES: "cpu", DeltaHours: 5}); err != nil {
		t.Fatalf("Record 2: %v", err)
	}

	got := ledger.Entries()
	if len(got) != 2 || got[0].Actor != "audit-actor" || got[0].Host != "host-a" || got[0].Timestamp != "2026-06-10T09:00:00Z" {
		t.Fatalf("unexpected enriched entries: %+v", got)
	}

	ts, err := ledger.FindRefund("C1", 42, "gres/gpu")
	if err != nil || ts != "2026-06-10T09:00:00Z" {
		t.Fatalf("FindRefund = (%q, %v)", ts, err)
	}
	if ts, err := ledger.FindRefund("c1", 42, "cpu"); err != nil || ts != "" {
		t.Fatalf("FindRefund different TRES = (%q, %v), want empty", ts, err)
	}

	res, err := ledger.Query(AuditFilter{Cluster: "c1", StartDate: "2026-06-01", EndDate: "2026-06-30"})
	if err != nil || len(res.Entries) != 1 || res.SkippedLines != 1 {
		t.Fatalf("Query(dated) = (%+v, %v), want 1 entry & 1 skipped", res, err)
	}

	// VerifyErr / RecordErr injection
	boom := errors.New("disk full")
	ledger.VerifyErr = boom
	if !errors.Is(ledger.VerifyWritable(), boom) {
		t.Fatalf("expected VerifyErr")
	}
	ledger.RecordErr = boom
	if !errors.Is(ledger.Record(AuditEntry{Op: "deposit"}), boom) {
		t.Fatalf("expected RecordErr")
	}

	// Disabled mode mirrors unset SLURMBANK_AUDIT_LOG.
	ledger.Disabled = true
	if err := ledger.VerifyWritable(); err != nil {
		t.Fatalf("disabled VerifyWritable: %v", err)
	}
	if err := ledger.Record(AuditEntry{Op: "deposit"}); err != nil {
		t.Fatalf("disabled Record: %v", err)
	}
	if _, err := ledger.Query(AuditFilter{}); err == nil {
		t.Fatalf("expected disabled Query error")
	}
}

func TestOSHostInfoActorVsUsername(t *testing.T) {
	// Not parallel: modifies USER env var.
	t.Setenv("USER", "spoofed-env-user")
	h := NewOSHostInfo()

	if got := h.Username(); got != "spoofed-env-user" {
		t.Fatalf("Username() = %q, want spoofed-env-user ($USER-first)", got)
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		if got := h.Actor(); got != u.Username {
			t.Fatalf("Actor() = %q, want OS user %q (user.Current-first)", got, u.Username)
		}
	}
}

func TestStaticHostInfoAndFixedClock(t *testing.T) {
	t.Parallel()
	h := NewStaticHostInfo("actor1", "user1", "host1")
	if h.Actor() != "actor1" || h.Username() != "user1" || h.Hostname() != "host1" {
		t.Fatalf("unexpected staticHostInfo: %q %q %q", h.Actor(), h.Username(), h.Hostname())
	}
	want := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	if got := NewFixedClock(want).Now(); !got.Equal(want) {
		t.Fatalf("FixedClock.Now() = %v, want %v", got, want)
	}
}

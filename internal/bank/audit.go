package bank

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// AuditEntry is a single JSONL record written to SLURMBANK_AUDIT_LOG on
// mutating banking operations (deposit, deduct, expire, refund).
type AuditEntry struct {
	Timestamp  string `json:"ts"`
	Op         string `json:"op"`
	Actor      string `json:"actor"`
	Host       string `json:"host"`
	Cluster    string `json:"cluster"`
	Account    string `json:"account"`
	TRES       string `json:"tres"`
	DeltaHours int64  `json:"delta_hours"`
	BeforeMins int64  `json:"before_mins"`
	AfterMins  int64  `json:"after_mins"`
	JobID      int64  `json:"job_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Forced     bool   `json:"forced,omitempty"`
}

// AuditFilter controls filtering for AuditLedger.Query.
type AuditFilter struct {
	Cluster   string
	Account   string
	TRES      string
	Op        string
	StartDate string // YYYY-MM-DD or RFC3339
	EndDate   string // YYYY-MM-DD or RFC3339
	Limit     int    // 0 = unlimited; returns the most recent N matching entries
}

func enrichAuditEntry(entry AuditEntry, clock Clock, host HostInfo) AuditEntry {
	if entry.Timestamp == "" {
		entry.Timestamp = defaultClock(clock).Now().UTC().Format(time.RFC3339)
	}
	if entry.Actor == "" {
		entry.Actor = defaultHostInfo(host).Actor()
	}
	if entry.Host == "" {
		entry.Host = defaultHostInfo(host).Hostname()
	}
	return entry
}

// FileAuditLedger implements AuditLedger backed by an append-only JSONL file
// guarded by an exclusive flock. When Path is empty, writes and refund checks
// are no-ops and Query returns an error.
type FileAuditLedger struct {
	Path  string
	Clock Clock
	Host  HostInfo
}

// NewFileAuditLedgerFromEnv constructs a FileAuditLedger configured from
// SLURMBANK_AUDIT_LOG.
func NewFileAuditLedgerFromEnv() *FileAuditLedger {
	return &FileAuditLedger{Path: strings.TrimSpace(os.Getenv("SLURMBANK_AUDIT_LOG"))}
}

func (l *FileAuditLedger) path() string {
	if l == nil {
		return ""
	}
	return strings.TrimSpace(l.Path)
}

// VerifyWritable fails closed if Path is explicitly configured but cannot be
// opened for append. When Path is empty, auditing is disabled (no-op).
func (l *FileAuditLedger) VerifyWritable() error {
	path := l.path()
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create audit log directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("audit log %s is not writable: %w", path, err)
	}
	return f.Close()
}

// Record appends an AuditEntry as a single compact JSONL line under an
// exclusive flock.
func (l *FileAuditLedger) Record(entry AuditEntry) error {
	path := l.path()
	if path == "" {
		return nil
	}
	entry = enrichAuditEntry(entry, l.Clock, l.Host)
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("failed to marshal audit entry: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create audit log directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("unable to open audit log %s: %w", path, err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("unable to lock audit log %s: %w", path, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("unable to write audit log %s: %w", path, err)
	}
	return nil
}

// FindRefund scans the configured audit log for an earlier refund matching
// (cluster, jobID, tres). It fails closed on malformed JSONL lines so log
// corruption cannot mask a prior refund.
func (l *FileAuditLedger) FindRefund(cluster string, jobID int64, tres string) (string, error) {
	path := l.path()
	if path == "" {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("unable to read audit log %s: %w", path, err)
	}
	defer f.Close()

	return scanAuditReaderForRefund(bufio.NewScanner(f), cluster, jobID, tres)
}

func scanAuditReaderForRefund(scanner *bufio.Scanner, cluster string, jobID int64, tres string) (string, error) {
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return "", fmt.Errorf("malformed audit log entry at line %d: %w", lineNum, err)
		}
		if matchesRefund(e, cluster, jobID, tres) {
			if e.Timestamp != "" {
				return e.Timestamp, nil
			}
			return "earlier", nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("error scanning audit log for duplicate refund: %w", err)
	}
	return "", nil
}

func matchesRefund(e AuditEntry, cluster string, jobID int64, tres string) bool {
	return e.Op == "refund" &&
		e.JobID == jobID &&
		strings.EqualFold(e.Cluster, cluster) &&
		e.TRES == tres
}

func parseAuditBound(s string, endOfDay bool) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if reYYYYMMDD.MatchString(s) {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, err
		}
		if endOfDay {
			return t.Add(24*time.Hour - time.Nanosecond), nil
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid date '%s': expected yyyy-mm-dd or RFC3339", s)
}

func parseAuditFilter(filter AuditFilter) (startTime, endTime time.Time, err error) {
	startTime, err = parseAuditBound(filter.StartDate, false)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	endTime, err = parseAuditBound(filter.EndDate, true)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if filter.Limit < 0 {
		return time.Time{}, time.Time{}, fmt.Errorf("limit must be non-negative")
	}
	return startTime, endTime, nil
}

func matchesAuditFilter(e AuditEntry, filter AuditFilter, startTime, endTime time.Time) (matched, badTimestamp bool) {
	if filter.Cluster != "" && !strings.EqualFold(e.Cluster, filter.Cluster) {
		return false, false
	}
	if filter.Account != "" && !strings.EqualFold(e.Account, filter.Account) {
		return false, false
	}
	if filter.TRES != "" && !strings.EqualFold(e.TRES, filter.TRES) {
		return false, false
	}
	if filter.Op != "" && !strings.EqualFold(e.Op, filter.Op) {
		return false, false
	}
	if !startTime.IsZero() || !endTime.IsZero() {
		ts, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			return false, true
		}
		if !startTime.IsZero() && ts.Before(startTime) {
			return false, false
		}
		if !endTime.IsZero() && ts.After(endTime) {
			return false, false
		}
	}
	return true, false
}

func finalizeAuditEntries(entries []AuditEntry, limit int) []AuditEntry {
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	return entries
}

// Query reads and filters entries from Path, skipping malformed JSONL lines and
// unparseable timestamps under date filters while reporting the skipped count.
func (l *FileAuditLedger) Query(filter AuditFilter) (AuditQueryResult, error) {
	path := l.path()
	if path == "" {
		return AuditQueryResult{}, fmt.Errorf("SLURMBANK_AUDIT_LOG is not set")
	}
	startTime, endTime, err := parseAuditFilter(filter)
	if err != nil {
		return AuditQueryResult{}, err
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return AuditQueryResult{Entries: []AuditEntry{}}, nil
		}
		return AuditQueryResult{}, fmt.Errorf("unable to read audit log %s: %w", path, err)
	}
	defer f.Close()

	var entries []AuditEntry
	skipped := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			skipped++
			continue
		}
		ok, badTS := matchesAuditFilter(e, filter, startTime, endTime)
		if badTS {
			skipped++
			continue
		}
		if ok {
			entries = append(entries, e)
		}
	}
	if err := scanner.Err(); err != nil {
		return AuditQueryResult{}, fmt.Errorf("error reading audit log %s: %w", path, err)
	}
	return AuditQueryResult{
		Entries:      finalizeAuditEntries(entries, filter.Limit),
		SkippedLines: skipped,
	}, nil
}

// MemoryAuditLedger implements AuditLedger in memory for parallel,
// filesystem-free tests.
type MemoryAuditLedger struct {
	mu        sync.RWMutex
	entries   []AuditEntry
	Clock     Clock
	Host      HostInfo
	Disabled  bool
	VerifyErr error
	RecordErr error
}

// NewMemoryAuditLedger returns an initialized MemoryAuditLedger.
func NewMemoryAuditLedger() *MemoryAuditLedger {
	return &MemoryAuditLedger{}
}

// VerifyWritable returns VerifyErr when set, or nil otherwise.
func (m *MemoryAuditLedger) VerifyWritable() error {
	if m.Disabled {
		return nil
	}
	return m.VerifyErr
}

// Record enriches and appends an AuditEntry in memory unless Disabled or
// RecordErr is set.
func (m *MemoryAuditLedger) Record(entry AuditEntry) error {
	if m.Disabled {
		return nil
	}
	if m.RecordErr != nil {
		return m.RecordErr
	}
	entry = enrichAuditEntry(entry, m.Clock, m.Host)
	m.mu.Lock()
	m.entries = append(m.entries, entry)
	m.mu.Unlock()
	return nil
}

// FindRefund returns the timestamp of the first matching refund entry.
func (m *MemoryAuditLedger) FindRefund(cluster string, jobID int64, tres string) (string, error) {
	if m.Disabled {
		return "", nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.entries {
		if matchesRefund(e, cluster, jobID, tres) {
			if e.Timestamp != "" {
				return e.Timestamp, nil
			}
			return "earlier", nil
		}
	}
	return "", nil
}

// Query filters in-memory audit entries using the same rules as FileAuditLedger.
func (m *MemoryAuditLedger) Query(filter AuditFilter) (AuditQueryResult, error) {
	if m.Disabled {
		return AuditQueryResult{}, fmt.Errorf("SLURMBANK_AUDIT_LOG is not set")
	}
	startTime, endTime, err := parseAuditFilter(filter)
	if err != nil {
		return AuditQueryResult{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var entries []AuditEntry
	skipped := 0
	for _, e := range m.entries {
		ok, badTS := matchesAuditFilter(e, filter, startTime, endTime)
		if badTS {
			skipped++
			continue
		}
		if ok {
			entries = append(entries, e)
		}
	}
	return AuditQueryResult{
		Entries:      finalizeAuditEntries(entries, filter.Limit),
		SkippedLines: skipped,
	}, nil
}

// Entries returns a snapshot copy of recorded entries for test assertions.
func (m *MemoryAuditLedger) Entries() []AuditEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AuditEntry, len(m.entries))
	copy(out, m.entries)
	return out
}

// QueryAudit reads and filters entries via the Service's configured AuditLedger.
func (s *Service) QueryAudit(filter AuditFilter) (AuditQueryResult, error) {
	return s.audit().Query(filter)
}

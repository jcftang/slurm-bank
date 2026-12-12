package bank

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

func auditLogPath() string {
	return strings.TrimSpace(os.Getenv("SLURMBANK_AUDIT_LOG"))
}

// verifyAuditWritable fails closed if SLURMBANK_AUDIT_LOG is explicitly configured
// but cannot be opened for append. When unset, auditing is disabled (no-op).
func verifyAuditWritable() error {
	path := auditLogPath()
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

// recordAudit appends an AuditEntry as a single JSONL line under an exclusive flock.
func recordAudit(entry AuditEntry) error {
	path := auditLogPath()
	if path == "" {
		return nil
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if entry.Actor == "" {
		entry.Actor = currentUsername()
	}
	if entry.Host == "" {
		if h, err := os.Hostname(); err == nil {
			entry.Host = h
		}
	}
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

// findExistingRefund scans the configured audit log for an earlier refund matching
// (cluster, jobID, tres). Returns the timestamp of the prior refund if found.
func findExistingRefund(cluster string, jobID int64, tres string) (string, error) {
	path := auditLogPath()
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

	return scanAuditForRefund(f, cluster, jobID, tres)
}

func scanAuditForRefund(r *os.File, cluster string, jobID int64, tres string) (string, error) {
	return scanAuditReaderForRefund(bufio.NewScanner(r), cluster, jobID, tres)
}

func scanAuditReaderForRefund(scanner *bufio.Scanner, cluster string, jobID int64, tres string) (string, error) {
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Op == "refund" &&
			e.JobID == jobID &&
			strings.EqualFold(e.Cluster, cluster) &&
			e.TRES == tres {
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

// AuditFilter controls filtering for QueryAudit.
type AuditFilter struct {
	Cluster   string
	Account   string
	TRES      string
	Op        string
	StartDate string // YYYY-MM-DD or RFC3339
	EndDate   string // YYYY-MM-DD or RFC3339
	Limit     int    // 0 = unlimited; returns the most recent N matching entries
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

// QueryAudit reads and filters entries from SLURMBANK_AUDIT_LOG.
func QueryAudit(filter AuditFilter) ([]AuditEntry, error) {
	path := auditLogPath()
	if path == "" {
		return nil, fmt.Errorf("SLURMBANK_AUDIT_LOG is not set")
	}
	startTime, err := parseAuditBound(filter.StartDate, false)
	if err != nil {
		return nil, err
	}
	endTime, err := parseAuditBound(filter.EndDate, true)
	if err != nil {
		return nil, err
	}
	if filter.Limit < 0 {
		return nil, fmt.Errorf("limit must be non-negative")
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []AuditEntry{}, nil
		}
		return nil, fmt.Errorf("unable to read audit log %s: %w", path, err)
	}
	defer f.Close()

	var entries []AuditEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if filter.Cluster != "" && !strings.EqualFold(e.Cluster, filter.Cluster) {
			continue
		}
		if filter.Account != "" && !strings.EqualFold(e.Account, filter.Account) {
			continue
		}
		if filter.TRES != "" && !strings.EqualFold(e.TRES, filter.TRES) {
			continue
		}
		if filter.Op != "" && !strings.EqualFold(e.Op, filter.Op) {
			continue
		}
		if !startTime.IsZero() || !endTime.IsZero() {
			ts, err := time.Parse(time.RFC3339, e.Timestamp)
			if err != nil {
				continue
			}
			if !startTime.IsZero() && ts.Before(startTime) {
				continue
			}
			if !endTime.IsZero() && ts.After(endTime) {
				continue
			}
		}
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading audit log %s: %w", path, err)
	}
	if filter.Limit > 0 && len(entries) > filter.Limit {
		entries = entries[len(entries)-filter.Limit:]
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	return entries, nil
}

// FormatAudit writes audit entries in text, json, or csv format.
func FormatAudit(entries []AuditEntry, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, entries)
	case "csv":
		rows := make([][]string, 0, len(entries))
		for _, e := range entries {
			jobStr := ""
			if e.JobID > 0 {
				jobStr = strconv.FormatInt(e.JobID, 10)
			}
			rows = append(rows, []string{
				e.Timestamp, e.Op, e.Actor, e.Host, e.Cluster, e.Account, e.TRES,
				strconv.FormatInt(e.DeltaHours, 10),
				strconv.FormatInt(e.BeforeMins, 10),
				strconv.FormatInt(e.AfterMins, 10),
				jobStr, e.Reason, strconv.FormatBool(e.Forced),
			})
		}
		return writeCSV(out, []string{
			"ts", "op", "actor", "host", "cluster", "account", "tres",
			"delta_hours", "before_mins", "after_mins", "job_id", "reason", "forced",
		}, rows)
	default:
		fmt.Fprintf(out, "%-20s %-12s %-10s %-12s %-14s %-12s %8s %10s %10s  %s\n",
			"Timestamp", "Op", "Actor", "Cluster", "Account", "TRES", "DeltaHr", "BeforeMin", "AfterMin", "Reason")
		fmt.Fprintf(out, "%s\n", strings.Repeat("-", 120))
		for _, e := range entries {
			reason := e.Reason
			if e.JobID > 0 {
				if reason != "" {
					reason = fmt.Sprintf("job=%d %s", e.JobID, reason)
				} else {
					reason = fmt.Sprintf("job=%d", e.JobID)
				}
			}
			fmt.Fprintf(out, "%-20s %-12s %-10s %-12s %-14s %-12s %8d %10d %10d  %s\n",
				e.Timestamp, e.Op, e.Actor, e.Cluster, e.Account, e.TRES,
				e.DeltaHours, e.BeforeMins, e.AfterMins, reason)
		}
		return nil
	}
}

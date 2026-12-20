package bank

import (
	"os"
	"os/user"
	"time"
)

// Locker serializes mutating operations for one or more (cluster, account) pairs.
type Locker interface {
	Lock(cluster string, accounts ...string) (release func(), err error)
}

// AuditQueryResult holds matched audit entries alongside the number of lines
// skipped due to malformed JSONL or unparseable timestamps under date filters.
type AuditQueryResult struct {
	Entries      []AuditEntry
	SkippedLines int
}

// AuditLedger verifies writability, appends JSONL records, detects prior
// refunds, and queries historical entries.
type AuditLedger interface {
	VerifyWritable() error
	Record(entry AuditEntry) error
	FindRefund(cluster string, jobID int64, tres string) (string, error)
	Query(filter AuditFilter) (AuditQueryResult, error)
}

// Clock supplies the current time.
type Clock interface {
	Now() time.Time
}

// HostInfo supplies identity and host metadata without reading global OS state
// directly inside banking operations.
type HostInfo interface {
	// Actor returns the OS identity for audit records (user.Current first, then $USER).
	Actor() string
	// Username returns the effective CLI username ($USER first, then user.Current).
	Username() string
	// Hostname returns the local host name.
	Hostname() string
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// NewRealClock returns a Clock backed by time.Now.
func NewRealClock() Clock { return realClock{} }

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

// NewFixedClock returns a Clock fixed at t for deterministic tests.
func NewFixedClock(t time.Time) Clock { return fixedClock{now: t} }

type osHostInfo struct{}

func (osHostInfo) Actor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

func (osHostInfo) Username() string {
	if v := os.Getenv("USER"); v != "" {
		return v
	}
	return osHostInfo{}.Actor()
}

func (osHostInfo) Hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// NewOSHostInfo returns a HostInfo backed by os/user and os.
func NewOSHostInfo() HostInfo { return osHostInfo{} }

type staticHostInfo struct {
	actor    string
	username string
	hostname string
}

func (h staticHostInfo) Actor() string    { return h.actor }
func (h staticHostInfo) Username() string { return h.username }
func (h staticHostInfo) Hostname() string { return h.hostname }

// NewStaticHostInfo returns a deterministic HostInfo for tests.
func NewStaticHostInfo(actor, username, hostname string) HostInfo {
	return staticHostInfo{actor: actor, username: username, hostname: hostname}
}

func defaultClock(c Clock) Clock {
	if c != nil {
		return c
	}
	return realClock{}
}

func defaultHostInfo(h HostInfo) HostInfo {
	if h != nil {
		return h
	}
	return osHostInfo{}
}

func defaultLocker(l Locker) Locker {
	if l != nil {
		return l
	}
	return NewFileLockerFromEnv()
}

func defaultAuditLedger(a AuditLedger, c Clock, h HostInfo) AuditLedger {
	if a != nil {
		return a
	}
	l := NewFileAuditLedgerFromEnv()
	l.Clock = defaultClock(c)
	l.Host = defaultHostInfo(h)
	return l
}

package bank

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

const defaultLockDir = "/var/lock/slurm-bank"

// accountLock represents an active non-blocking advisory flock on an account.
type accountLock struct {
	file *os.File
}

// Release unlocks and closes the underlying lock file.
func (l *accountLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

// FileLocker implements Locker using non-blocking advisory flocks on files
// matching the POSIX cksum convention of legacy sbank-bank-common so Bash and
// Go processes serialize against the same lock file.
type FileLocker struct {
	Dir string
}

// NewFileLockerFromEnv constructs a FileLocker using SLURMBANK_LOCK_DIR (or
// defaultLockDir when unset).
func NewFileLockerFromEnv() *FileLocker {
	return &FileLocker{Dir: os.Getenv("SLURMBANK_LOCK_DIR")}
}

func (l *FileLocker) dir() string {
	if l != nil && l.Dir != "" {
		return l.Dir
	}
	return defaultLockDir
}

func (l *FileLocker) acquire(cluster, account string) (*accountLock, error) {
	lockDir := l.dir()

	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create %s; set SLURMBANK_LOCK_DIR to a writable lock directory shared by all sbank administration hosts", lockDir)
	}

	lockPath := filepath.Join(lockDir, LockFilename(cluster, account))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("lock directory %s is not writable; set SLURMBANK_LOCK_DIR to a writable shared directory", lockDir)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another sbank deposit/deduct operation is already changing %s on %s", account, cluster)
	}

	return &accountLock{file: f}, nil
}

// Lock acquires non-blocking advisory locks on all specified accounts in
// canonical case-insensitive sorted order to prevent deadlocks.
func (l *FileLocker) Lock(cluster string, accounts ...string) (func(), error) {
	ordered := canonicalAccounts(accounts)
	if len(ordered) == 0 {
		return func() {}, nil
	}

	locks := make([]*accountLock, 0, len(ordered))
	for _, acct := range ordered {
		lk, err := l.acquire(cluster, acct)
		if err != nil {
			for i := len(locks) - 1; i >= 0; i-- {
				locks[i].Release()
			}
			return nil, err
		}
		locks = append(locks, lk)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(locks) - 1; i >= 0; i-- {
				locks[i].Release()
			}
		})
	}, nil
}

// MemoryLocker implements Locker in memory for parallel, filesystem-free tests.
type MemoryLocker struct {
	mu   sync.Mutex
	held map[string]struct{}
}

// NewMemoryLocker returns an initialized MemoryLocker.
func NewMemoryLocker() *MemoryLocker {
	return &MemoryLocker{held: make(map[string]struct{})}
}

// Lock acquires non-blocking in-memory locks for all specified accounts in
// canonical case-insensitive sorted order.
func (m *MemoryLocker) Lock(cluster string, accounts ...string) (func(), error) {
	ordered := canonicalAccounts(accounts)
	if len(ordered) == 0 {
		return func() {}, nil
	}

	clusterKey := strings.ToLower(cluster)
	keys := make([]string, len(ordered))
	for i, acct := range ordered {
		keys[i] = clusterKey + "|" + strings.ToLower(acct)
	}

	m.mu.Lock()
	if m.held == nil {
		m.held = make(map[string]struct{})
	}
	for i, key := range keys {
		if _, busy := m.held[key]; busy {
			m.mu.Unlock()
			return nil, fmt.Errorf("another sbank deposit/deduct operation is already changing %s on %s", ordered[i], cluster)
		}
	}
	for _, key := range keys {
		m.held[key] = struct{}{}
	}
	m.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			for _, key := range keys {
				delete(m.held, key)
			}
			m.mu.Unlock()
		})
	}, nil
}

// canonicalAccounts deduplicates accounts case-insensitively and sorts them
// by lower-case name, preserving the first seen casing for error messages.
func canonicalAccounts(accounts []string) []string {
	if len(accounts) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(accounts))
	out := make([]string, 0, len(accounts))
	for _, acct := range accounts {
		k := strings.ToLower(acct)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, acct)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}

// LockFilename computes the deterministic, case-insensitive lock filename
// matching: sbank.<sanitized_key>.<posix_cksum>.lock.
func LockFilename(cluster, account string) string {
	identity := strings.ToLower(cluster + "|" + account)
	var b strings.Builder
	for i := 0; i < len(identity) && i < 120; i++ {
		c := identity[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return fmt.Sprintf("sbank.%s.%d.lock", b.String(), posixCksum([]byte(identity)))
}

// posixCksum implements POSIX.2 cksum CRC-32 (polynomial 0x04C11DB7, MSB-first,
// length appended in base-256 little-endian octets, bitwise inverted).
func posixCksum(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc = (crc << 8) ^ posixCRCTable[byte(crc>>24)^b]
	}
	for n := len(data); n > 0; n >>= 8 {
		crc = (crc << 8) ^ posixCRCTable[byte(crc>>24)^byte(n&0xff)]
	}
	return ^crc
}

var posixCRCTable = func() [256]uint32 {
	var t [256]uint32
	for i := 0; i < 256; i++ {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = (c << 1) ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

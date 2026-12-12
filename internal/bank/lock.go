package bank

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const defaultLockDir = "/var/lock/slurm-bank"

// AccountLock represents an active non-blocking advisory flock on an account.
type AccountLock struct {
	file *os.File
}

// Release unlocks and closes the underlying lock file.
func (l *AccountLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

// AcquireAccountLock acquires a non-blocking advisory flock for (cluster, account).
// Lock filenames match the POSIX cksum convention of legacy sbank-bank-common so
// Bash and Go processes serialize against the same lock file.
func AcquireAccountLock(cluster, account string) (*AccountLock, error) {
	lockDir := os.Getenv("SLURMBANK_LOCK_DIR")
	if lockDir == "" {
		lockDir = defaultLockDir
	}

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

	return &AccountLock{file: f}, nil
}

// AcquireAccountLocks acquires non-blocking locks on two accounts in canonical
// sorted order to avoid deadlocks during transfers.
func AcquireAccountLocks(cluster, acctA, acctB string) (release func(), err error) {
	first, second := acctA, acctB
	if strings.ToLower(first) > strings.ToLower(second) {
		first, second = second, first
	}
	l1, err := AcquireAccountLock(cluster, first)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(first, second) {
		return l1.Release, nil
	}
	l2, err := AcquireAccountLock(cluster, second)
	if err != nil {
		l1.Release()
		return nil, err
	}
	return func() {
		l2.Release()
		l1.Release()
	}, nil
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

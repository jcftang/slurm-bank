package bank

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

// Service orchestrates sbank operations against injected domain adapters.
// Nil adapters default to production OS/Slurm adapters without mutating Service,
// making zero-value or partially configured Services safe under t.Parallel().
type Service struct {
	Backend slurm.Backend
	Locker  Locker
	Audit   AuditLedger
	Clock   Clock
	Host    HostInfo
	Debug   bool
	LogOut  io.Writer
}

func (s *Service) backend() slurm.Backend {
	if s.Backend != nil {
		return s.Backend
	}
	return slurm.NewExecAdapter(s.Debug, s.LogOut)
}

func (s *Service) locker() Locker {
	return defaultLocker(s.Locker)
}

func (s *Service) clock() Clock {
	return defaultClock(s.Clock)
}

func (s *Service) hostInfo() HostInfo {
	return defaultHostInfo(s.Host)
}

func (s *Service) audit() AuditLedger {
	return defaultAuditLedger(s.Audit, s.Clock, s.Host)
}

func (s *Service) debugf(format string, args ...any) {
	if s.Debug && s.LogOut != nil {
		fmt.Fprintf(s.LogOut, "DEBUG: "+format+"\n", args...)
	}
}

// withLockedAudit enforces the fail-closed mutation lifecycle in one place:
// VerifyWritable -> Lock(sorted, case-insensitive) -> defer release -> fn(record).
func (s *Service) withLockedAudit(
	_ context.Context,
	cluster string,
	accounts []string,
	fn func(record func(AuditEntry) error) error,
) error {
	ledger := s.audit()
	if err := ledger.VerifyWritable(); err != nil {
		return err
	}
	release, err := s.locker().Lock(cluster, accounts...)
	if err != nil {
		return err
	}
	defer release()

	clock := s.clock()
	host := s.hostInfo()
	record := func(entry AuditEntry) error {
		return ledger.Record(enrichAuditEntry(entry, clock, host))
	}
	return fn(record)
}

type tresShareState struct {
	LimitSet  bool
	Limit     int64
	Used      int64
	Run       int64
	Committed int64
}

func accountLimit(rec slurm.Account, t TRES) (Limit, error) {
	if t.IsCPU() {
		return ParseLimitField(rec.CPULimitField, "CPU limit")
	}
	m, err := ParseTRESMap(rec.TRESLimitsField)
	if err != nil {
		return Limit{}, err
	}
	return m.Limit(t, t.String()+" limit")
}

func (s *Service) readAccountRecord(ctx context.Context, cluster, account string) (slurm.Account, error) {
	return s.backend().AccountRecord(ctx, cluster, account)
}

func (s *Service) requireClusterTRES(ctx context.Context, cluster string, t TRES) error {
	rawTRES, err := s.backend().ClusterTRES(ctx, cluster)
	if err != nil {
		return err
	}
	m, err := ParseTRESMap(rawTRES)
	if err != nil {
		return err
	}
	if _, found := m.Lookup(t); !found {
		return fmt.Errorf("cluster %s does not report %s as a tracked TRES; configure AccountingStorageTRES=%s and restart/reconfigure Slurm as required", cluster, t, t)
	}
	return nil
}

func (s *Service) requireTRESEnforcement(ctx context.Context, cluster string, t TRES) error {
	cfg, err := s.backend().ClusterConfig(ctx, cluster)
	if err != nil {
		return err
	}
	label := t.HourLabel()
	if strings.ToLower(strings.TrimSpace(cfg.PriorityType)) != "priority/multifactor" {
		return fmt.Errorf("%s banking requires PriorityType=priority/multifactor on %s", label, cluster)
	}
	if !cfg.HasTRES(t.String()) {
		return fmt.Errorf("%s banking requires AccountingStorageTRES to include %s on %s", label, t, cluster)
	}
	if !cfg.EnforcesLimits() {
		return fmt.Errorf("%s banking requires AccountingStorageEnforce to include limits (safe or all also qualify)", label)
	}
	return nil
}

func (s *Service) readTRESShareState(ctx context.Context, cluster string, rec slurm.Account, t TRES) (tresShareState, error) {
	raw, err := s.backend().LiveShareState(ctx, cluster, rec.Name, rec.AssocID)
	if err != nil {
		return tresShareState{}, err
	}

	dbLim, err := accountLimit(rec, t)
	if err != nil {
		return tresShareState{}, err
	}
	shareLimMap, err := ParseTRESMap(raw.LimitsField)
	if err != nil {
		return tresShareState{}, err
	}
	shareLim, err := shareLimMap.Limit(t, "sshare "+t.String()+" limit")
	if err != nil {
		return tresShareState{}, err
	}

	if dbLim.Set != shareLim.Set {
		return tresShareState{}, fmt.Errorf("database and slurmctld disagree on whether the %s limit is set; retry after accounting state synchronizes", t)
	}

	var st tresShareState
	if dbLim.Set {
		if dbLim.Mins != shareLim.Mins {
			return tresShareState{}, fmt.Errorf("database %s limit (%d) does not match slurmctld (%d); retry after accounting state synchronizes", t, dbLim.Mins, shareLim.Mins)
		}
		st.LimitSet = true
		st.Limit = dbLim.Mins
	}

	rawMap, err := ParseTRESMap(raw.RawField)
	if err != nil {
		return tresShareState{}, err
	}
	if val, ok := rawMap.Lookup(t); ok {
		st.Used, err = ParseUint(val, t.String()+" used minutes")
		if err != nil {
			return tresShareState{}, err
		}
	}

	runMap, err := ParseTRESMap(raw.RunField)
	if err != nil {
		return tresShareState{}, err
	}
	if val, ok := runMap.Lookup(t); ok {
		st.Run, err = ParseUint(val, t.String()+" running commitment minutes")
		if err != nil {
			return tresShareState{}, err
		}
	}

	// Reserve two extra minutes to account for sshare sub-minute truncation on
	// GrpTRESRaw and TRESRunMins.
	committed, err := SafeAdd(st.Used, st.Run)
	if err != nil {
		return tresShareState{}, err
	}
	committed, err = SafeAdd(committed, 2)
	if err != nil {
		return tresShareState{}, err
	}
	st.Committed = committed
	return st, nil
}

func (s *Service) verifyLimitUnchanged(ctx context.Context, cluster, account string, t TRES, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	lim, err := accountLimit(rec, t)
	if err != nil {
		return err
	}
	if !lim.Set {
		return fmt.Errorf("%s limit became unset concurrently; no update was made", t.LimitKey())
	}
	if lim.Mins != expected {
		return fmt.Errorf("%s limit changed concurrently (%d, expected %d); no update was made", t.LimitKey(), lim.Mins, expected)
	}
	return nil
}

func (s *Service) verifyLimitWritten(ctx context.Context, cluster, account string, t TRES, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	lim, err := accountLimit(rec, t)
	if err != nil {
		return err
	}
	if !lim.Set {
		return fmt.Errorf("%s update returned success but the limit is now unset", t.LimitKey())
	}
	if lim.Mins != expected {
		return fmt.Errorf("%s update returned success but read-back was %d, expected %d", t.LimitKey(), lim.Mins, expected)
	}
	return nil
}

// Deposit adds hours to an account's TRES allocation and records an optional
// reason in the audit ledger.
func (s *Service) Deposit(ctx context.Context, cluster, account, timeStr, tres, reason string) error {
	_, _, err := s.depositCore(ctx, cluster, account, timeStr, tres, "deposit", 0, reason, false)
	return err
}

func (s *Service) depositCore(ctx context.Context, cluster, account, timeStr, tres, op string, jobID int64, reason string, forced bool) (beforeMins, afterMins int64, err error) {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return 0, 0, err
	}
	t, err := ParseTRES(tres)
	if err != nil {
		return 0, 0, err
	}

	// Preserve historical behavior: zero-hour deposit is a successful no-op.
	if timeStr == "0" {
		return 0, 0, nil
	}

	hours, minutes, err := ParseHours(timeStr)
	if err != nil {
		return 0, 0, err
	}

	err = s.withLockedAudit(ctx, cluster, []string{account}, func(record func(AuditEntry) error) error {
		var derr error
		beforeMins, afterMins, _, derr = s.depositUnlocked(ctx, cluster, account, hours, minutes, t, op, jobID, reason, forced, record)
		return derr
	})
	return beforeMins, afterMins, err
}

func (s *Service) depositUnlocked(
	ctx context.Context,
	cluster, account string,
	hours, minutes int64,
	t TRES,
	op string,
	jobID int64,
	reason string,
	forced bool,
	record func(AuditEntry) error,
) (beforeMins, afterMins int64, committed bool, err error) {
	if op == "refund" && jobID > 0 && !forced {
		if dupTS, err := s.audit().FindRefund(cluster, jobID, t.String()); err != nil {
			return 0, 0, false, err
		} else if dupTS != "" {
			return 0, 0, false, fmt.Errorf("job %d on %s (%s) was already refunded on %s; pass --force to override", jobID, cluster, t, dupTS)
		}
	}

	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return 0, 0, false, err
	}

	var prevLimit, newLimit int64
	if t.IsCPU() {
		lim, err := accountLimit(rec, t)
		if err != nil {
			return 0, 0, false, err
		}
		if !lim.Set {
			return 0, 0, false, fmt.Errorf("CPU limit is unset; refusing to assume an unset account-level limit has a zero balance")
		}
		prevLimit = lim.Mins
		newLimit, err = SafeAdd(prevLimit, minutes)
		if err != nil {
			return 0, 0, false, err
		}
		if err := s.verifyLimitUnchanged(ctx, cluster, account, t, prevLimit); err != nil {
			return 0, 0, false, err
		}
		s.debugf("Updating CPU account limit: %d + %d = %d minutes", prevLimit, minutes, newLimit)
	} else {
		if rec.ParentName == "" {
			return 0, 0, false, fmt.Errorf("%s banking is not supported on the root association because Slurm does not enforce GrpTRESMins there", t)
		}
		if err := s.requireClusterTRES(ctx, cluster, t); err != nil {
			return 0, 0, false, err
		}
		if err := s.requireTRESEnforcement(ctx, cluster, t); err != nil {
			return 0, 0, false, err
		}
		st, err := s.readTRESShareState(ctx, cluster, rec, t)
		if err != nil {
			return 0, 0, false, err
		}

		if st.LimitSet {
			prevLimit = st.Limit
			newLimit, err = SafeAdd(st.Limit, minutes)
			if err != nil {
				return 0, 0, false, err
			}
			if err := s.verifyLimitUnchanged(ctx, cluster, account, t, st.Limit); err != nil {
				return 0, 0, false, err
			}
		} else {
			rec, err = s.readAccountRecord(ctx, cluster, account)
			if err != nil {
				return 0, 0, false, err
			}
			st, err = s.readTRESShareState(ctx, cluster, rec, t)
			if err != nil {
				return 0, 0, false, err
			}
			if st.LimitSet {
				return 0, 0, false, fmt.Errorf("%s limit changed while initializing the bank; retry", t)
			}
			prevLimit = -1
			newLimit, err = SafeAdd(st.Committed, minutes)
			if err != nil {
				return 0, 0, false, err
			}
		}
		s.debugf("Updating %s allocation to %d minutes", t, newLimit)
	}

	if err := s.backend().SetAccountLimits(ctx, cluster, rec.Name, []slurm.LimitUpdate{{TRES: t.String(), Mins: newLimit}}); err != nil {
		return 0, 0, false, err
	}
	if err := s.verifyLimitWritten(ctx, cluster, account, t, newLimit); err != nil {
		return prevLimit, newLimit, true, err
	}
	if err := record(AuditEntry{
		Op:         op,
		Cluster:    cluster,
		Account:    rec.Name,
		TRES:       t.String(),
		DeltaHours: hours,
		BeforeMins: prevLimit,
		AfterMins:  newLimit,
		JobID:      jobID,
		Reason:     reason,
		Forced:     forced,
	}); err != nil {
		return prevLimit, newLimit, true, err
	}
	return prevLimit, newLimit, true, nil
}

// Deduct subtracts hours from an account's TRES allocation and records an
// optional reason in the audit ledger.
func (s *Service) Deduct(ctx context.Context, cluster, account, timeStr, tres, reason string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return err
	}
	t, err := ParseTRES(tres)
	if err != nil {
		return err
	}
	hours, minutes, err := ParseHours(timeStr)
	if err != nil {
		return err
	}

	return s.withLockedAudit(ctx, cluster, []string{account}, func(record func(AuditEntry) error) error {
		return s.deductUnlocked(ctx, cluster, account, timeStr, hours, minutes, t, "deduct", reason, record)
	})
}

func (s *Service) deductUnlocked(
	ctx context.Context,
	cluster, account, timeStr string,
	hours, minutes int64,
	t TRES,
	op, reason string,
	record func(AuditEntry) error,
) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}

	var expected, newLimit int64
	if t.IsCPU() {
		lim, err := accountLimit(rec, t)
		if err != nil {
			return err
		}
		if !lim.Set {
			return fmt.Errorf("CPU limit is unset; refusing to deduct from an account with no account-level CPU limit")
		}
		expected = lim.Mins
		if expected < minutes {
			return fmt.Errorf("cannot deduct %s CPU-hours; configured allocation is only %d CPU-minutes", timeStr, expected)
		}
		newLimit = expected - minutes
		if err := s.verifyLimitUnchanged(ctx, cluster, account, t, expected); err != nil {
			return err
		}
		s.debugf("Updating CPU account limit: %d - %d = %d minutes", expected, minutes, newLimit)
	} else {
		if rec.ParentName == "" {
			return fmt.Errorf("%s banking is not supported on the root association because Slurm does not enforce GrpTRESMins there", t)
		}
		if err := s.requireClusterTRES(ctx, cluster, t); err != nil {
			return err
		}
		if err := s.requireTRESEnforcement(ctx, cluster, t); err != nil {
			return err
		}
		st, err := s.readTRESShareState(ctx, cluster, rec, t)
		if err != nil {
			return err
		}
		if !st.LimitSet {
			return fmt.Errorf("no account-level %s limit is set; initialize a finite bank with sbank deposit first", t)
		}
		expected = st.Limit
		var withdrawable int64
		if expected > st.Committed {
			withdrawable = expected - st.Committed
		}
		unit := t.UnitPrefix()
		if minutes > withdrawable {
			return fmt.Errorf("cannot deduct %s %s-hours; only %d %s-minutes are withdrawable after effective usage and running-job commitments", timeStr, unit, withdrawable, unit)
		}

		// Refresh immediately before lowering the limit.
		rec, err = s.readAccountRecord(ctx, cluster, account)
		if err != nil {
			return err
		}
		st, err = s.readTRESShareState(ctx, cluster, rec, t)
		if err != nil {
			return err
		}
		if !st.LimitSet {
			return fmt.Errorf("%s limit became unset concurrently; no deduction was made", t)
		}
		if st.Limit != expected {
			return fmt.Errorf("%s limit changed concurrently (%d, expected %d); no deduction was made", t, st.Limit, expected)
		}
		withdrawable = 0
		if expected > st.Committed {
			withdrawable = expected - st.Committed
		}
		if minutes > withdrawable {
			return fmt.Errorf("cannot deduct %s %s-hours after refreshing running commitments; only %d %s-minutes are withdrawable", timeStr, unit, withdrawable, unit)
		}
		newLimit = expected - minutes
		s.debugf("Updating %s allocation: %d - %d = %d minutes", t, expected, minutes, newLimit)
	}

	if err := s.backend().SetAccountLimits(ctx, cluster, rec.Name, []slurm.LimitUpdate{{TRES: t.String(), Mins: newLimit}}); err != nil {
		return err
	}
	if err := s.verifyLimitWritten(ctx, cluster, account, t, newLimit); err != nil {
		return err
	}
	return record(AuditEntry{
		Op:         op,
		Cluster:    cluster,
		Account:    rec.Name,
		TRES:       t.String(),
		DeltaHours: -hours,
		BeforeMins: expected,
		AfterMins:  newLimit,
		Reason:     reason,
	})
}

// Transfer atomically moves hours from fromAccount to toAccount on cluster
// under deterministic dual-account locks, rolling back the debit if the credit fails.
func (s *Service) Transfer(ctx context.Context, cluster, fromAccount, toAccount, timeStr, tres, reason string) error {
	if err := requireClusterAndAccount(cluster, fromAccount); err != nil {
		return err
	}
	if err := requireFlag(toAccount, "destination account"); err != nil {
		return err
	}
	if strings.EqualFold(fromAccount, toAccount) {
		return fmt.Errorf("source and destination accounts must be different")
	}
	t, err := ParseTRES(tres)
	if err != nil {
		return err
	}
	hours, minutes, err := ParseHours(timeStr)
	if err != nil {
		return err
	}

	return s.withLockedAudit(ctx, cluster, []string{fromAccount, toAccount}, func(record func(AuditEntry) error) error {
		// Pre-flight destination validation before debiting source.
		dstRec, err := s.readAccountRecord(ctx, cluster, toAccount)
		if err != nil {
			return fmt.Errorf("destination account check failed: %w", err)
		}
		if t.IsCPU() {
			if lim, err := accountLimit(dstRec, t); err != nil {
				return err
			} else if !lim.Set {
				return fmt.Errorf("destination account %s has unset CPU limit; refusing transfer", dstRec.Name)
			}
		} else if dstRec.ParentName == "" {
			return fmt.Errorf("%s banking is not supported on destination root association", t)
		}

		outReason := fmt.Sprintf("to=%s", toAccount)
		inReason := fmt.Sprintf("from=%s", fromAccount)
		if reason != "" {
			outReason += " " + reason
			inReason += " " + reason
		}

		if err := s.deductUnlocked(ctx, cluster, fromAccount, timeStr, hours, minutes, t, "transfer_out", outReason, record); err != nil {
			return err
		}
		if _, _, committed, err := s.depositUnlocked(ctx, cluster, toAccount, hours, minutes, t, "transfer_in", 0, inReason, false, record); err != nil {
			if committed {
				return fmt.Errorf("transfer credit to %s committed in Slurm but post-write check failed (not rolling back to avoid duplicating hours): %w", toAccount, err)
			}
			if _, _, _, rbErr := s.depositUnlocked(ctx, cluster, fromAccount, hours, minutes, t, "transfer_rollback", 0, "rollback: "+err.Error(), false, record); rbErr != nil {
				return fmt.Errorf("transfer credit to %s failed (%v) AND rollback to %s failed (%v)", toAccount, err, fromAccount, rbErr)
			}
			return fmt.Errorf("transfer credit to %s failed (source %s rolled back): %w", toAccount, fromAccount, err)
		}
		return nil
	})
}

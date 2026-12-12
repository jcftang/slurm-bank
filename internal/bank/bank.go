package bank

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

// Service orchestrates sbank operations against a Slurm Client.
type Service struct {
	Slurm  *slurm.Client
	Debug  bool
	LogOut io.Writer
}

func (s *Service) debugf(format string, args ...any) {
	if s.Debug && s.LogOut != nil {
		fmt.Fprintf(s.LogOut, "DEBUG: "+format+"\n", args...)
	}
}

type accountRecord struct {
	Name       string
	ParentName string
	AssocID    int64
	CPUField   string
	TRESField  string
}

type tresShareState struct {
	LimitSet  bool
	Limit     int64
	Used      int64
	Run       int64
	Committed int64
}

func (s *Service) readAccountRecord(ctx context.Context, cluster, account string) (accountRecord, error) {
	out, _, err := s.Slurm.RunSacctmgr(ctx,
		"-nP", "list", "associations",
		"Clusters="+cluster,
		"Accounts="+account,
		"Format=Account,User,Partition,ParentName,ID,GrpCPUMins,GrpTRESMins%1000",
		"WOPLimits",
	)
	if err != nil {
		return accountRecord{}, fmt.Errorf("unable to read account %s on cluster %s", account, cluster)
	}

	var matched []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) >= 7 && fields[1] == "" && fields[2] == "" {
			matched = append(matched, line)
		}
	}
	if len(matched) != 1 {
		return accountRecord{}, fmt.Errorf("expected exactly one account-level association for %s on %s; found %d", account, cluster, len(matched))
	}

	fields := strings.Split(matched[0], "|")
	if fields[0] == "" {
		return accountRecord{}, fmt.Errorf("unexpected empty account name in association record for %s on %s", account, cluster)
	}
	assocID, err := ParseUint(fields[4], "account association ID")
	if err != nil {
		return accountRecord{}, err
	}

	return accountRecord{
		Name:       fields[0],
		ParentName: fields[3],
		AssocID:    assocID,
		CPUField:   fields[5],
		TRESField:  fields[6],
	}, nil
}

func parseCPULimit(field string) (val int64, set bool, err error) {
	if field == "" || field == "-1" {
		return 0, false, nil
	}
	v, err := ParseUint(field, "CPU limit")
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}

func (s *Service) requireClusterTRES(ctx context.Context, cluster, tres string) error {
	out, _, err := s.Slurm.RunSacctmgr(ctx,
		"-nP", "list", "cluster",
		"Names="+cluster,
		"Format=Cluster,TRES%1000",
	)
	if err != nil {
		return fmt.Errorf("unable to read tracked TRES for cluster %s", cluster)
	}

	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return fmt.Errorf("expected exactly one cluster record for %s; found %d", cluster, len(lines))
	}
	fields := strings.SplitN(lines[0], "|", 2)
	clusterTRES := ""
	if len(fields) == 2 {
		clusterTRES = fields[1]
	}
	_, found, err := ExtractTRES(clusterTRES, tres)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cluster %s does not report %s as a tracked TRES; configure AccountingStorageTRES=%s and restart/reconfigure Slurm as required", cluster, tres, tres)
	}
	return nil
}

func (s *Service) requireTRESEnforcement(ctx context.Context, cluster, tres string) error {
	if err := s.Slurm.RequireBinary(s.Slurm.Scontrol, "scontrol is required to verify TRES accounting enforcement"); err != nil {
		return err
	}
	out, _, err := s.Slurm.RunScontrol(ctx, "-M", cluster, "show", "config")
	if err != nil {
		return fmt.Errorf("unable to read slurm.conf state from cluster %s", cluster)
	}

	var priorityType, accountingTRES, enforce string
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.ToLower(strings.TrimSpace(v))
		switch key {
		case "prioritytype":
			if priorityType == "" {
				priorityType = val
			}
		case "accountingstoragetres":
			if accountingTRES == "" {
				accountingTRES = val
			}
		case "accountingstorageenforce":
			if enforce == "" {
				enforce = val
			}
		}
	}

	label := "TRES"
	if IsGPUTRES(tres) {
		label = "GPU-hour"
	} else if tres == "billing" {
		label = "billing-hour"
	}

	if priorityType != "priority/multifactor" {
		return fmt.Errorf("%s banking requires PriorityType=priority/multifactor on %s", label, cluster)
	}

	hasTRES := false
	for _, item := range strings.Split(accountingTRES, ",") {
		if strings.TrimSpace(item) == tres {
			hasTRES = true
			break
		}
	}
	if !hasTRES {
		return fmt.Errorf("%s banking requires AccountingStorageTRES to include %s on %s", label, tres, cluster)
	}

	enforceOK := false
	for _, item := range strings.Split(enforce, ",") {
		switch strings.TrimSpace(item) {
		case "limits", "safe", "all":
			enforceOK = true
		}
	}
	if !enforceOK {
		return fmt.Errorf("%s banking requires AccountingStorageEnforce to include limits (safe or all also qualify)", label)
	}
	return nil
}

func (s *Service) readTRESShareState(ctx context.Context, cluster string, rec accountRecord, tres string) (tresShareState, error) {
	if err := s.Slurm.RequireBinary(s.Slurm.Sshare, "sshare is required for safe TRES accounting"); err != nil {
		return tresShareState{}, err
	}
	out, _, err := s.Slurm.RunSshare(ctx,
		"-M", cluster,
		"-A", rec.Name,
		"-a", "-n", "-P",
		"-o", "ID,User,GrpTRESMins,GrpTRESRaw,TRESRunMins",
	)
	if err != nil {
		return tresShareState{}, fmt.Errorf("unable to read live usage from sshare for %s on %s; TRES banking requires priority/multifactor", rec.Name, cluster)
	}

	idStr := fmt.Sprintf("%d", rec.AssocID)
	var matched [][]string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) == 5 && fields[0] == idStr && fields[1] == "" {
			matched = append(matched, fields)
		}
	}
	if len(matched) != 1 {
		return tresShareState{}, fmt.Errorf("expected one live sshare row for account association %d (%s); found %d", rec.AssocID, rec.Name, len(matched))
	}

	shareLimits, shareRaw, shareRun := matched[0][2], matched[0][3], matched[0][4]

	dbVal, dbSet, err := ExtractTRES(rec.TRESField, tres)
	if err != nil {
		return tresShareState{}, err
	}
	if dbVal == "-1" {
		dbSet = false
		dbVal = ""
	}

	shareVal, shareSet, err := ExtractTRES(shareLimits, tres)
	if err != nil {
		return tresShareState{}, err
	}
	if shareVal == "-1" {
		shareSet = false
		shareVal = ""
	}

	if dbSet != shareSet {
		return tresShareState{}, fmt.Errorf("database and slurmctld disagree on whether the %s limit is set; retry after accounting state synchronizes", tres)
	}

	var st tresShareState
	if dbSet {
		dbUint, err := ParseUint(dbVal, "database "+tres+" limit")
		if err != nil {
			return tresShareState{}, err
		}
		shareUint, err := ParseUint(shareVal, "sshare "+tres+" limit")
		if err != nil {
			return tresShareState{}, err
		}
		if dbUint != shareUint {
			return tresShareState{}, fmt.Errorf("database %s limit (%d) does not match slurmctld (%d); retry after accounting state synchronizes", tres, dbUint, shareUint)
		}
		st.LimitSet = true
		st.Limit = dbUint
	}

	rawVal, rawSet, err := ExtractTRES(shareRaw, tres)
	if err != nil {
		return tresShareState{}, err
	}
	if rawSet {
		st.Used, err = ParseUint(rawVal, tres+" used minutes")
		if err != nil {
			return tresShareState{}, err
		}
	}

	runVal, runSet, err := ExtractTRES(shareRun, tres)
	if err != nil {
		return tresShareState{}, err
	}
	if runSet {
		st.Run, err = ParseUint(runVal, tres+" running commitment minutes")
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

func (s *Service) verifyCPULimitUnchanged(ctx context.Context, cluster, account string, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	val, set, err := parseCPULimit(rec.CPUField)
	if err != nil {
		return err
	}
	if !set {
		return fmt.Errorf("CPU limit became unset concurrently; no update was made")
	}
	if val != expected {
		return fmt.Errorf("CPU limit changed concurrently (%d, expected %d); no update was made", val, expected)
	}
	return nil
}

func (s *Service) verifyCPULimitWritten(ctx context.Context, cluster, account string, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	val, set, err := parseCPULimit(rec.CPUField)
	if err != nil {
		return err
	}
	if !set {
		return fmt.Errorf("CPU update returned success but the limit is now unset")
	}
	if val != expected {
		return fmt.Errorf("CPU update returned success but read-back was %d, expected %d", val, expected)
	}
	return nil
}

func (s *Service) verifyTRESLimitUnchanged(ctx context.Context, cluster, account, tres string, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	valStr, set, err := ExtractTRES(rec.TRESField, tres)
	if err != nil {
		return err
	}
	if valStr == "-1" {
		set = false
	}
	if !set {
		return fmt.Errorf("%s limit became unset concurrently; no update was made", tres)
	}
	val, err := ParseUint(valStr, "current "+tres+" limit")
	if err != nil {
		return err
	}
	if val != expected {
		return fmt.Errorf("%s limit changed concurrently (%d, expected %d); no update was made", tres, val, expected)
	}
	return nil
}

func (s *Service) verifyTRESLimitWritten(ctx context.Context, cluster, account, tres string, expected int64) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	valStr, set, err := ExtractTRES(rec.TRESField, tres)
	if err != nil {
		return err
	}
	if valStr == "-1" {
		set = false
	}
	if !set {
		return fmt.Errorf("%s update returned success but the limit is now unset", tres)
	}
	val, err := ParseUint(valStr, "updated "+tres+" limit")
	if err != nil {
		return err
	}
	if val != expected {
		return fmt.Errorf("%s update returned success but read-back was %d, expected %d", tres, val, expected)
	}
	return nil
}

// Deposit adds hours to an account's cpu, gres/gpu, or billing allocation.
func (s *Service) Deposit(ctx context.Context, cluster, account, timeStr, tres string) error {
	return s.DepositWithReason(ctx, cluster, account, timeStr, tres, "")
}

// DepositWithReason adds hours and optionally records a reason in the audit log.
func (s *Service) DepositWithReason(ctx context.Context, cluster, account, timeStr, tres, reason string) error {
	_, _, err := s.depositCore(ctx, cluster, account, timeStr, tres, "deposit", 0, reason, false)
	return err
}

func (s *Service) depositCore(ctx context.Context, cluster, account, timeStr, tres, op string, jobID int64, reason string, forced bool) (beforeMins, afterMins int64, err error) {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return 0, 0, err
	}
	if err := ValidateTRES(tres); err != nil {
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

	if err := verifyAuditWritable(); err != nil {
		return 0, 0, err
	}

	lock, err := AcquireAccountLock(cluster, account)
	if err != nil {
		return 0, 0, err
	}
	defer lock.Release()

	before, after, _, err := s.depositUnlocked(ctx, cluster, account, hours, minutes, tres, op, jobID, reason, forced)
	return before, after, err
}

func (s *Service) depositUnlocked(ctx context.Context, cluster, account string, hours, minutes int64, tres, op string, jobID int64, reason string, forced bool) (beforeMins, afterMins int64, committed bool, err error) {
	if op == "refund" && jobID > 0 && !forced {
		if dupTS, err := findExistingRefund(cluster, jobID, tres); err != nil {
			return 0, 0, false, err
		} else if dupTS != "" {
			return 0, 0, false, fmt.Errorf("job %d on %s (%s) was already refunded on %s; pass --force to override", jobID, cluster, tres, dupTS)
		}
	}

	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return 0, 0, false, err
	}

	if tres == "cpu" {
		expected, set, err := parseCPULimit(rec.CPUField)
		if err != nil {
			return 0, 0, false, err
		}
		if !set {
			return 0, 0, false, fmt.Errorf("CPU limit is unset; refusing to assume an unset account-level limit has a zero balance")
		}
		newLimit, err := SafeAdd(expected, minutes)
		if err != nil {
			return 0, 0, false, err
		}
		if err := s.verifyCPULimitUnchanged(ctx, cluster, account, expected); err != nil {
			return 0, 0, false, err
		}
		s.debugf("Updating CPU account limit: %d + %d = %d minutes", expected, minutes, newLimit)
		if _, _, err := s.Slurm.RunSacctmgr(ctx,
			"-i", "modify", "account",
			"account="+rec.Name,
			"set", fmt.Sprintf("GrpCPUMins=%d", newLimit),
			"where", "cluster="+cluster,
		); err != nil {
			return 0, 0, false, fmt.Errorf("failed to update CPU limit for account %s", rec.Name)
		}
		if err := s.verifyCPULimitWritten(ctx, cluster, account, newLimit); err != nil {
			return expected, newLimit, true, err
		}
		if err := recordAudit(AuditEntry{
			Op:         op,
			Cluster:    cluster,
			Account:    rec.Name,
			TRES:       tres,
			DeltaHours: hours,
			BeforeMins: expected,
			AfterMins:  newLimit,
			JobID:      jobID,
			Reason:     reason,
			Forced:     forced,
		}); err != nil {
			return expected, newLimit, true, err
		}
		return expected, newLimit, true, nil
	}

	// Non-CPU TRES path (gres/gpu, gres/gpu:<model>, billing, node, license/*)
	if rec.ParentName == "" {
		return 0, 0, false, fmt.Errorf("%s banking is not supported on the root association because Slurm does not enforce GrpTRESMins there", tres)
	}
	if err := s.requireClusterTRES(ctx, cluster, tres); err != nil {
		return 0, 0, false, err
	}
	if err := s.requireTRESEnforcement(ctx, cluster, tres); err != nil {
		return 0, 0, false, err
	}
	st, err := s.readTRESShareState(ctx, cluster, rec, tres)
	if err != nil {
		return 0, 0, false, err
	}

	var prevLimit, newLimit int64
	if st.LimitSet {
		prevLimit = st.Limit
		newLimit, err = SafeAdd(st.Limit, minutes)
		if err != nil {
			return 0, 0, false, err
		}
		if err := s.verifyTRESLimitUnchanged(ctx, cluster, account, tres, st.Limit); err != nil {
			return 0, 0, false, err
		}
	} else {
		rec, err = s.readAccountRecord(ctx, cluster, account)
		if err != nil {
			return 0, 0, false, err
		}
		st, err = s.readTRESShareState(ctx, cluster, rec, tres)
		if err != nil {
			return 0, 0, false, err
		}
		if st.LimitSet {
			return 0, 0, false, fmt.Errorf("%s limit changed while initializing the bank; retry", tres)
		}
		prevLimit = -1
		newLimit, err = SafeAdd(st.Committed, minutes)
		if err != nil {
			return 0, 0, false, err
		}
	}

	s.debugf("Updating %s allocation to %d minutes", tres, newLimit)
	if _, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "modify", "account",
		"account="+rec.Name,
		"set", fmt.Sprintf("GrpTRESMins=%s=%d", tres, newLimit),
		"where", "cluster="+cluster,
	); err != nil {
		return 0, 0, false, fmt.Errorf("failed to update %s limit for account %s", tres, rec.Name)
	}
	if err := s.verifyTRESLimitWritten(ctx, cluster, account, tres, newLimit); err != nil {
		return prevLimit, newLimit, true, err
	}
	if err := recordAudit(AuditEntry{
		Op:         op,
		Cluster:    cluster,
		Account:    rec.Name,
		TRES:       tres,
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

// Deduct subtracts hours from an account's TRES allocation.
func (s *Service) Deduct(ctx context.Context, cluster, account, timeStr, tres string) error {
	return s.DeductWithReason(ctx, cluster, account, timeStr, tres, "")
}

// DeductWithReason subtracts hours and optionally records a reason in the audit log.
func (s *Service) DeductWithReason(ctx context.Context, cluster, account, timeStr, tres, reason string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return err
	}
	if err := ValidateTRES(tres); err != nil {
		return err
	}

	hours, minutes, err := ParseHours(timeStr)
	if err != nil {
		return err
	}

	if err := verifyAuditWritable(); err != nil {
		return err
	}

	lock, err := AcquireAccountLock(cluster, account)
	if err != nil {
		return err
	}
	defer lock.Release()

	return s.deductUnlocked(ctx, cluster, account, timeStr, hours, minutes, tres, "deduct", reason)
}

func (s *Service) deductUnlocked(ctx context.Context, cluster, account, timeStr string, hours, minutes int64, tres, op, reason string) error {
	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}

	if tres == "cpu" {
		expected, set, err := parseCPULimit(rec.CPUField)
		if err != nil {
			return err
		}
		if !set {
			return fmt.Errorf("CPU limit is unset; refusing to deduct from an account with no account-level CPU limit")
		}
		if expected < minutes {
			return fmt.Errorf("cannot deduct %s CPU-hours; configured allocation is only %d CPU-minutes", timeStr, expected)
		}
		newLimit := expected - minutes
		if err := s.verifyCPULimitUnchanged(ctx, cluster, account, expected); err != nil {
			return err
		}
		s.debugf("Updating CPU account limit: %d - %d = %d minutes", expected, minutes, newLimit)
		if _, _, err := s.Slurm.RunSacctmgr(ctx,
			"-i", "modify", "account",
			"account="+rec.Name,
			"set", fmt.Sprintf("GrpCPUMins=%d", newLimit),
			"where", "cluster="+cluster,
		); err != nil {
			return fmt.Errorf("failed to update CPU limit for account %s", rec.Name)
		}
		if err := s.verifyCPULimitWritten(ctx, cluster, account, newLimit); err != nil {
			return err
		}
		return recordAudit(AuditEntry{
			Op:         op,
			Cluster:    cluster,
			Account:    rec.Name,
			TRES:       tres,
			DeltaHours: -hours,
			BeforeMins: expected,
			AfterMins:  newLimit,
			Reason:     reason,
		})
	}

	// Non-CPU TRES path
	if rec.ParentName == "" {
		return fmt.Errorf("%s banking is not supported on the root association because Slurm does not enforce GrpTRESMins there", tres)
	}
	if err := s.requireClusterTRES(ctx, cluster, tres); err != nil {
		return err
	}
	if err := s.requireTRESEnforcement(ctx, cluster, tres); err != nil {
		return err
	}
	st, err := s.readTRESShareState(ctx, cluster, rec, tres)
	if err != nil {
		return err
	}
	if !st.LimitSet {
		return fmt.Errorf("no account-level %s limit is set; initialize a finite bank with sbank deposit first", tres)
	}
	expected := st.Limit
	var withdrawable int64
	if expected > st.Committed {
		withdrawable = expected - st.Committed
	}
	unit := tres
	if IsGPUTRES(tres) {
		unit = "GPU"
	} else if tres == "billing" {
		unit = "billing"
	}
	if minutes > withdrawable {
		return fmt.Errorf("cannot deduct %s %s-hours; only %d %s-minutes are withdrawable after effective usage and running-job commitments", timeStr, unit, withdrawable, unit)
	}

	// Refresh immediately before lowering the limit.
	rec, err = s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	st, err = s.readTRESShareState(ctx, cluster, rec, tres)
	if err != nil {
		return err
	}
	if !st.LimitSet {
		return fmt.Errorf("%s limit became unset concurrently; no deduction was made", tres)
	}
	if st.Limit != expected {
		return fmt.Errorf("%s limit changed concurrently (%d, expected %d); no deduction was made", tres, st.Limit, expected)
	}
	withdrawable = 0
	if expected > st.Committed {
		withdrawable = expected - st.Committed
	}
	if minutes > withdrawable {
		return fmt.Errorf("cannot deduct %s %s-hours after refreshing running commitments; only %d %s-minutes are withdrawable", timeStr, unit, withdrawable, unit)
	}

	newLimit := expected - minutes
	s.debugf("Updating %s allocation: %d - %d = %d minutes", tres, expected, minutes, newLimit)
	if _, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "modify", "account",
		"account="+rec.Name,
		"set", fmt.Sprintf("GrpTRESMins=%s=%d", tres, newLimit),
		"where", "cluster="+cluster,
	); err != nil {
		return fmt.Errorf("failed to update %s limit for account %s", tres, rec.Name)
	}
	if err := s.verifyTRESLimitWritten(ctx, cluster, account, tres, newLimit); err != nil {
		return err
	}
	return recordAudit(AuditEntry{
		Op:         op,
		Cluster:    cluster,
		Account:    rec.Name,
		TRES:       tres,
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
	if tres == "" {
		tres = "cpu"
	}
	if err := ValidateTRES(tres); err != nil {
		return err
	}
	hours, minutes, err := ParseHours(timeStr)
	if err != nil {
		return err
	}
	if err := verifyAuditWritable(); err != nil {
		return err
	}

	release, err := AcquireAccountLocks(cluster, fromAccount, toAccount)
	if err != nil {
		return err
	}
	defer release()

	// Pre-flight destination validation before debiting source.
	dstRec, err := s.readAccountRecord(ctx, cluster, toAccount)
	if err != nil {
		return fmt.Errorf("destination account check failed: %w", err)
	}
	if tres == "cpu" {
		if _, set, err := parseCPULimit(dstRec.CPUField); err != nil {
			return err
		} else if !set {
			return fmt.Errorf("destination account %s has unset CPU limit; refusing transfer", dstRec.Name)
		}
	} else if dstRec.ParentName == "" {
		return fmt.Errorf("%s banking is not supported on destination root association", tres)
	}

	outReason := fmt.Sprintf("to=%s", toAccount)
	inReason := fmt.Sprintf("from=%s", fromAccount)
	if reason != "" {
		outReason += " " + reason
		inReason += " " + reason
	}

	if err := s.deductUnlocked(ctx, cluster, fromAccount, timeStr, hours, minutes, tres, "transfer_out", outReason); err != nil {
		return err
	}
	if _, _, committed, err := s.depositUnlocked(ctx, cluster, toAccount, hours, minutes, tres, "transfer_in", 0, inReason, false); err != nil {
		if committed {
			return fmt.Errorf("transfer credit to %s committed in Slurm but post-write check failed (not rolling back to avoid duplicating hours): %w", toAccount, err)
		}
		if _, _, _, rbErr := s.depositUnlocked(ctx, cluster, fromAccount, hours, minutes, tres, "transfer_rollback", 0, "rollback: "+err.Error(), false); rbErr != nil {
			return fmt.Errorf("transfer credit to %s failed (%v) AND rollback to %s failed (%v)", toAccount, err, fromAccount, rbErr)
		}
		return fmt.Errorf("transfer credit to %s failed (source %s rolled back): %w", toAccount, fromAccount, err)
	}
	return nil
}

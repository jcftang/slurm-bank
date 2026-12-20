package bank

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

// Type aliases re-exported from internal/slurm to avoid duplicate row structs.
type (
	CoordinatorRow = slurm.CoordinatorRow
	ProjectRow     = slurm.ProjectRow
	UserRow        = slurm.UserRow
)

// UserAccountResult holds a user's default account query result.
type UserAccountResult struct {
	User           string `json:"user"`
	Cluster        string `json:"cluster"`
	DefaultAccount string `json:"default_account"`
	RawText        string `json:"-"`
}

func validateAndBuildPolicy(p slurm.PolicyFields) (slurm.PolicyFields, bool, error) {
	hasAny := false
	if p.Parent != "" {
		if err := ValidateIdentifier(p.Parent, "parent account"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.Org != "" {
		if err := ValidateFreeText(p.Org, "organization"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.Description != "" {
		if err := ValidateFreeText(p.Description, "description"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.Partition != "" {
		if err := ValidateIdentifier(p.Partition, "partition"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.DefaultAccount != "" {
		if err := ValidateIdentifier(p.DefaultAccount, "default account"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.AdminLevel != "" {
		if err := ValidateAdminLevel(p.AdminLevel); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.QOS != "" {
		if err := ValidateSlurmList(p.QOS, "QOS"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.DefaultQOS != "" {
		if err := ValidateIdentifier(p.DefaultQOS, "default QOS"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.Fairshare != "" {
		if err := ValidateFairshare(p.Fairshare); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.MaxJobs != "" {
		if err := ValidateLimitInt(p.MaxJobs, "MaxJobs"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.MaxSubmitJobs != "" {
		if err := ValidateLimitInt(p.MaxSubmitJobs, "MaxSubmitJobs"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.GrpTRES != "" {
		if err := ValidateTRESSpec(p.GrpTRES, "GrpTRES"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	if p.MaxTRESMins != "" {
		if err := ValidateTRESSpec(p.MaxTRESMins, "MaxTRESMins"); err != nil {
			return p, false, err
		}
		hasAny = true
	}
	return p, hasAny, nil
}

// ProjectCreateOptions configures sbank project create.
type ProjectCreateOptions struct {
	Cluster     string
	Account     string
	Parent      string // defaults to "root"
	Org         string
	Description string
	QOS         string
	DefaultQOS  string
	Fairshare   string
}

// ProjectCreate creates a Slurm account with optional hierarchy/policy metadata.
func (s *Service) ProjectCreate(ctx context.Context, opts ProjectCreateOptions) error {
	if err := requireClusterAndAccount(opts.Cluster, opts.Account); err != nil {
		return err
	}
	parent := opts.Parent
	if parent == "" {
		parent = "root"
	} else if err := ValidateIdentifier(parent, "parent account"); err != nil {
		return err
	}
	policy, _, err := validateAndBuildPolicy(slurm.PolicyFields{
		Org:         opts.Org,
		Description: opts.Description,
		QOS:         opts.QOS,
		DefaultQOS:  opts.DefaultQOS,
		Fairshare:   opts.Fairshare,
	})
	if err != nil {
		return err
	}
	return s.backend().CreateAccount(ctx, slurm.CreateAccountOptions{
		Cluster: opts.Cluster,
		Account: opts.Account,
		Parent:  parent,
		Policy:  policy,
	})
}

// ProjectModifyOptions configures sbank project modify.
type ProjectModifyOptions struct {
	Cluster       string
	Account       string
	Parent        string
	Org           string
	Description   string
	QOS           string
	DefaultQOS    string
	Fairshare     string
	MaxJobs       string
	MaxSubmitJobs string
	GrpTRES       string
}

// ProjectModify updates attributes and policy limits on an existing Slurm account.
func (s *Service) ProjectModify(ctx context.Context, opts ProjectModifyOptions) error {
	if err := requireClusterAndAccount(opts.Cluster, opts.Account); err != nil {
		return err
	}
	policy, hasAny, err := validateAndBuildPolicy(slurm.PolicyFields{
		Parent:        opts.Parent,
		Org:           opts.Org,
		Description:   opts.Description,
		QOS:           opts.QOS,
		DefaultQOS:    opts.DefaultQOS,
		Fairshare:     opts.Fairshare,
		MaxJobs:       opts.MaxJobs,
		MaxSubmitJobs: opts.MaxSubmitJobs,
		GrpTRES:       opts.GrpTRES,
	})
	if err != nil {
		return err
	}
	if !hasAny {
		return fmt.Errorf("no modification fields specified")
	}
	return s.backend().ModifyAccount(ctx, slurm.ModifyAccountOptions{
		Cluster: opts.Cluster,
		Account: opts.Account,
		Policy:  policy,
	})
}

// ProjectSuspend freezes an account (MaxSubmitJobs=0) without wiping its balance.
func (s *Service) ProjectSuspend(ctx context.Context, cluster, account, reason string) error {
	return s.projectSetSubmitHold(ctx, cluster, account, 0, "suspend", reason)
}

// ProjectResume unfreezes a suspended account (MaxSubmitJobs=-1).
func (s *Service) ProjectResume(ctx context.Context, cluster, account, reason string) error {
	return s.projectSetSubmitHold(ctx, cluster, account, -1, "resume", reason)
}

func (s *Service) projectSetSubmitHold(ctx context.Context, cluster, account string, maxSubmit int, op, reason string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return err
	}
	return s.withLockedAudit(ctx, cluster, []string{account}, func(record func(AuditEntry) error) error {
		rec, err := s.readAccountRecord(ctx, cluster, account)
		if err != nil {
			return err
		}
		if err := s.backend().SetSubmitHold(ctx, cluster, rec.Name, maxSubmit); err != nil {
			return err
		}
		return record(AuditEntry{
			Op:      op,
			Cluster: cluster,
			Account: rec.Name,
			TRES:    "all",
			Reason:  reason,
		})
	})
}

// ProjectCoordinatorAdd assigns a user as coordinator (PI) for an account.
func (s *Service) ProjectCoordinatorAdd(ctx context.Context, account, username string) error {
	if err := requireFlag(account, "account"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	return s.backend().AddCoordinator(ctx, account, username)
}

// ProjectCoordinatorDel removes a user as coordinator for an account.
func (s *Service) ProjectCoordinatorDel(ctx context.Context, account, username string) error {
	if err := requireFlag(account, "account"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	return s.backend().DeleteCoordinator(ctx, account, username)
}

// ProjectCoordinators lists coordinators for one or all accounts.
func (s *Service) ProjectCoordinators(ctx context.Context, account string) ([]CoordinatorRow, error) {
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return nil, err
		}
	}
	rows, err := s.backend().ListCoordinators(ctx, account)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []CoordinatorRow{}
	}
	return rows, nil
}

// ProjectDelete deletes a Slurm account under parent (defaults to "root").
func (s *Service) ProjectDelete(ctx context.Context, cluster, account, parent string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return err
	}
	if parent == "" {
		parent = "root"
	} else if err := ValidateIdentifier(parent, "parent account"); err != nil {
		return err
	}
	return s.backend().DeleteAccount(ctx, cluster, account, parent)
}

// ProjectList returns unique cluster/account associations (and raw text when pipeFormat is false).
func (s *Service) ProjectList(ctx context.Context, cluster string, verbose, pipeFormat bool) ([]ProjectRow, string, error) {
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return nil, "", err
		}
	}
	rows, rawText, err := s.backend().ListAccounts(ctx, cluster, verbose, pipeFormat)
	if err != nil {
		return nil, "", err
	}
	if rows == nil {
		rows = []ProjectRow{}
	}
	return rows, rawText, nil
}

// ProjectUserAddOptions configures sbank project useradd.
type ProjectUserAddOptions struct {
	Cluster     string
	Account     string
	Username    string
	SetDefault  bool
	Partition   string
	QOS         string
	Fairshare   string
	MaxTRESMins string
}

// ProjectUserAddWithOptions associates a user with an account with optional policy limits.
func (s *Service) ProjectUserAddWithOptions(ctx context.Context, opts ProjectUserAddOptions) error {
	if err := requireClusterAndAccount(opts.Cluster, opts.Account); err != nil {
		return err
	}
	if err := requireFlag(opts.Username, "user"); err != nil {
		return err
	}
	policy, _, err := validateAndBuildPolicy(slurm.PolicyFields{
		Partition:   opts.Partition,
		QOS:         opts.QOS,
		Fairshare:   opts.Fairshare,
		MaxTRESMins: opts.MaxTRESMins,
	})
	if err != nil {
		return err
	}
	return s.backend().AddProjectUser(ctx, slurm.AddProjectUserOptions{
		Cluster:    opts.Cluster,
		Account:    opts.Account,
		Username:   opts.Username,
		SetDefault: opts.SetDefault,
		Policy:     policy,
	})
}

// ProjectUserDel removes a user association from an account.
func (s *Service) ProjectUserDel(ctx context.Context, cluster, account, username string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	if err := requireFlag(account, "account"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	return s.backend().DeleteProjectUser(ctx, cluster, account, username)
}

func recordExpireEntry(record func(AuditEntry) error, cluster, account string, t TRES, beforeMins int64, reason string) error {
	var deltaHrs int64
	if beforeMins > 0 {
		deltaHrs = -minsToHrs(beforeMins)
	}
	return record(AuditEntry{
		Op:         "expire",
		Cluster:    cluster,
		Account:    account,
		TRES:       t.String(),
		DeltaHours: deltaHrs,
		BeforeMins: beforeMins,
		AfterMins:  0,
		Reason:     reason,
	})
}

// ProjectExpireWithOptions zeroes CPU, GPU, billing, other supported TRES, or all banked limits under the account lock.
func (s *Service) ProjectExpireWithOptions(ctx context.Context, cluster, account, tres, reason string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
		return err
	}
	if tres == "" {
		tres = "cpu"
	}
	var targetTRES TRES
	if tres != "all" {
		var err error
		targetTRES, err = ParseTRES(tres)
		if err != nil {
			return err
		}
	}

	return s.withLockedAudit(ctx, cluster, []string{account}, func(record func(AuditEntry) error) error {
		rec, err := s.readAccountRecord(ctx, cluster, account)
		if err != nil {
			return err
		}

		type expireTarget struct {
			tres       TRES
			beforeMins int64
		}
		var targets []expireTarget

		if tres == "all" {
			cpuLim, err := accountLimit(rec, TRESCPU)
			if err != nil {
				return err
			}
			beforeCPU := int64(-1)
			if cpuLim.Set {
				beforeCPU = cpuLim.Mins
			}
			targets = append(targets, expireTarget{tres: TRESCPU, beforeMins: beforeCPU})

			// Preserve deterministic order from Slurm's TRES field for audit entries.
			seen := make(map[string]bool)
			for _, item := range strings.Split(rec.TRESLimitsField, ",") {
				item = strings.TrimSpace(item)
				if item == "" {
					continue
				}
				k, v, ok := strings.Cut(item, "=")
				k = strings.TrimSpace(k)
				v = strings.TrimSpace(v)
				if !ok || k == "cpu" {
					continue
				}
				if seen[k] {
					return fmt.Errorf("duplicate %s entries in Slurm TRES data", k)
				}
				seen[k] = true
				lim, err := ParseLimitField(v, k+" limit")
				if err != nil {
					if ValidateTRES(k) == nil {
						return err
					}
					continue
				}
				if !lim.Set {
					continue
				}
				if t, err := ParseTRES(k); err == nil {
					targets = append(targets, expireTarget{tres: t, beforeMins: lim.Mins})
				}
			}
		} else {
			lim, err := accountLimit(rec, targetTRES)
			if err != nil {
				return err
			}
			before := int64(-1)
			if lim.Set {
				before = lim.Mins
			}
			targets = append(targets, expireTarget{tres: targetTRES, beforeMins: before})
		}

		updates := make([]slurm.LimitUpdate, len(targets))
		for i, tgt := range targets {
			updates[i] = slurm.LimitUpdate{TRES: tgt.tres.String(), Mins: 0}
		}
		if err := s.backend().SetAccountLimits(ctx, cluster, rec.Name, updates); err != nil {
			return err
		}
		for _, tgt := range targets {
			if err := s.verifyLimitWritten(ctx, cluster, account, tgt.tres, 0); err != nil {
				return err
			}
		}
		for _, tgt := range targets {
			if err := recordExpireEntry(record, cluster, rec.Name, tgt.tres, tgt.beforeMins, reason); err != nil {
				return err
			}
		}
		return nil
	})
}

// UserCreateOptions configures sbank user create.
type UserCreateOptions struct {
	Cluster        string
	Account        string
	Username       string
	DefaultAccount string
	AdminLevel     string
	QOS            string
	Fairshare      string
}

// UserCreateWithOptions adds a user with optional account/policy attributes.
func (s *Service) UserCreateWithOptions(ctx context.Context, opts UserCreateOptions) error {
	if err := requireClusterAndAccount(opts.Cluster, opts.Account); err != nil {
		return err
	}
	if err := requireFlag(opts.Username, "user"); err != nil {
		return err
	}
	policy, _, err := validateAndBuildPolicy(slurm.PolicyFields{
		DefaultAccount: opts.DefaultAccount,
		AdminLevel:     opts.AdminLevel,
		QOS:            opts.QOS,
		Fairshare:      opts.Fairshare,
	})
	if err != nil {
		return err
	}
	return s.backend().CreateUser(ctx, slurm.CreateUserOptions{
		Cluster:  opts.Cluster,
		Account:  opts.Account,
		Username: opts.Username,
		Policy:   policy,
	})
}

// UserDelete removes a user (optionally scoped to an account) from a cluster.
func (s *Service) UserDelete(ctx context.Context, cluster, account, username string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
	}
	return s.backend().DeleteUser(ctx, cluster, account, username)
}

// UserModifyOptions configures sbank user modify.
type UserModifyOptions struct {
	Cluster        string
	Account        string
	Username       string
	DefaultAccount string
	AdminLevel     string
	QOS            string
	DefaultQOS     string
	Fairshare      string
	MaxJobs        string
	MaxSubmitJobs  string
	MaxTRESMins    string
}

// UserModify modifies a user's attributes or per-user association limits.
func (s *Service) UserModify(ctx context.Context, opts UserModifyOptions) error {
	if err := requireFlag(opts.Cluster, "cluster"); err != nil {
		return err
	}
	if err := requireFlag(opts.Username, "user"); err != nil {
		return err
	}
	if opts.Account != "" {
		if err := ValidateIdentifier(opts.Account, "account"); err != nil {
			return err
		}
	}
	policy, hasAny, err := validateAndBuildPolicy(slurm.PolicyFields{
		DefaultAccount: opts.DefaultAccount,
		AdminLevel:     opts.AdminLevel,
		QOS:            opts.QOS,
		DefaultQOS:     opts.DefaultQOS,
		Fairshare:      opts.Fairshare,
		MaxJobs:        opts.MaxJobs,
		MaxSubmitJobs:  opts.MaxSubmitJobs,
		MaxTRESMins:    opts.MaxTRESMins,
	})
	if err != nil {
		return err
	}
	if !hasAny {
		return fmt.Errorf("no modification fields specified")
	}
	return s.backend().ModifyUser(ctx, slurm.ModifyUserOptions{
		Cluster:  opts.Cluster,
		Account:  opts.Account,
		Username: opts.Username,
		Policy:   policy,
	})
}

// UserList returns matching users (and raw text when pipeFormat is false).
func (s *Service) UserList(ctx context.Context, cluster, account, username string, verbose, pipeFormat bool) ([]UserRow, string, error) {
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return nil, "", err
		}
	}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return nil, "", err
		}
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return nil, "", err
		}
	}
	rows, rawText, err := s.backend().ListUsers(ctx, slurm.ListUsersOptions{
		Cluster:    cluster,
		Account:    account,
		Username:   username,
		Verbose:    verbose,
		PipeFormat: pipeFormat,
	})
	if err != nil {
		return nil, "", err
	}
	if rows == nil {
		rows = []UserRow{}
	}
	return rows, rawText, nil
}

// UserDefaultAccount returns the trimmed default account for a user (or effective CLI user).
func (s *Service) UserDefaultAccount(ctx context.Context, cluster, username string) (string, error) {
	if username == "" {
		username = s.hostInfo().Username()
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return "", err
		}
	}
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return "", err
		}
	}
	return s.backend().DefaultAccount(ctx, cluster, username)
}

// UserAccount queries a user's default account (including verbose Slurm output when requested).
func (s *Service) UserAccount(ctx context.Context, cluster, username string, verbose bool) (UserAccountResult, error) {
	if username == "" {
		username = s.hostInfo().Username()
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return UserAccountResult{}, err
		}
	}
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return UserAccountResult{}, err
		}
	}
	if verbose {
		raw, err := s.backend().DefaultAccountVerbose(ctx, cluster, username)
		if err != nil {
			return UserAccountResult{}, err
		}
		return UserAccountResult{User: username, Cluster: cluster, RawText: raw}, nil
	}
	acct, err := s.backend().DefaultAccount(ctx, cluster, username)
	if err != nil {
		return UserAccountResult{}, err
	}
	return UserAccountResult{User: username, Cluster: cluster, DefaultAccount: acct}, nil
}

// Submit shows the user's balance, parses and checks the job script once against
// account balance, and runs sbatch.
func (s *Service) Submit(ctx context.Context, scriptPath string, out, errOut io.Writer) error {
	if scriptPath == "" {
		return fmt.Errorf("must specify job script name")
	}
	directives, err := ParseSbatchFile(scriptPath)
	if err != nil {
		return err
	}

	username := s.hostInfo().Username()
	fmt.Fprintf(errOut, "log: Getting balance for %s\n", username)
	rep, err := s.BalanceStatement(ctx, StatementOptions{})
	if err != nil {
		fmt.Fprintf(errOut, "warn: unable to retrieve balance: %s\n", err)
	} else if err := FormatBalanceReport(rep, "text", out); err != nil {
		fmt.Fprintf(errOut, "warn: unable to format balance: %s\n", err)
	}

	fmt.Fprintf(errOut, "log: Checking script before submitting\n")
	res, err := s.balanceCheckParsedScript(ctx, directives, "", "cpu")
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "warn: %s\n", w)
	}
	if err != nil {
		return fmt.Errorf("balance check failed (%w); not submitting %s", err, scriptPath)
	}
	if err := FormatBalanceCheck(res, "text", true, out); err != nil {
		return fmt.Errorf("balance check failed (%w); not submitting %s", err, scriptPath)
	}
	if !res.Sufficient {
		return fmt.Errorf("balance check failed; not submitting %s", scriptPath)
	}

	fmt.Fprintf(errOut, "log: sbatch'ing the script\n")
	stdout, stderr, err := s.backend().SubmitBatch(ctx, scriptPath)
	_, _ = out.Write(stdout)
	_, _ = errOut.Write(stderr)
	return err
}

// RefundJobWithOptions refunds CPU, GPU, billing, or other supported TRES hours
// for a job with audit deduplication.
func (s *Service) RefundJobWithOptions(ctx context.Context, cluster, account string, jobID int64, tres, reason string, forced bool) error {
	if jobID <= 0 {
		return fmt.Errorf("jobid must be greater than 0")
	}
	t, err := ParseTRES(tres)
	if err != nil {
		return err
	}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
	}

	sacctCluster := ""
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return err
		}
		sacctCluster = cluster
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
	}

	var hours int64
	if t.IsCPU() {
		resolvedAcct, cpuTimeStr, err := s.backend().JobCPUTime(ctx, sacctCluster, account, jobID)
		if err != nil {
			return err
		}
		account = resolvedAcct
		hours, err = ParseSlurmTimeToHours(cpuTimeStr)
		if err != nil {
			return fmt.Errorf("failed to calculate hours from CPUTime '%s'", cpuTimeStr)
		}
	} else {
		resolvedAcct, allocTRES, elapsed, err := s.backend().JobTRESElapsed(ctx, sacctCluster, account, jobID)
		if err != nil {
			return err
		}
		account = resolvedAcct
		tresCount, err := ParseAllocTRES(allocTRES, t)
		if err != nil {
			return fmt.Errorf("jobid %d: %w", jobID, err)
		}
		elapsedSecs, err := ParseSlurmTimeToSeconds(elapsed)
		if err != nil {
			return fmt.Errorf("failed to parse Elapsed '%s' for jobid %d", elapsed, jobID)
		}
		totalTRESSecs, err := safeMul(tresCount, elapsedSecs)
		if err != nil {
			return err
		}
		hours, err = roundSecsToHours(totalTRESSecs, fmt.Sprintf("refund time overflows safe range for jobid %d", jobID))
		if err != nil {
			return err
		}
	}

	_, _, err = s.depositCore(ctx, cluster, account, strconv.FormatInt(hours, 10), t.String(), "refund", jobID, reason, forced)
	return err
}

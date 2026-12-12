package bank

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

type policyFields struct {
	Parent         string
	Org            string
	Description    string
	Partition      string
	DefaultAccount string
	AdminLevel     string
	QOS            string
	DefaultQOS     string
	Fairshare      string
	MaxJobs        string
	MaxSubmitJobs  string
	GrpTRES        string
	MaxTRESMins    string
}

func appendPolicyArgs(args []string, p policyFields) ([]string, error) {
	if p.Parent != "" {
		if err := ValidateIdentifier(p.Parent, "parent account"); err != nil {
			return nil, err
		}
		args = append(args, "Parent="+p.Parent)
	}
	if p.Org != "" {
		if err := ValidateFreeText(p.Org, "organization"); err != nil {
			return nil, err
		}
		args = append(args, "Organization="+p.Org)
	}
	if p.Description != "" {
		if err := ValidateFreeText(p.Description, "description"); err != nil {
			return nil, err
		}
		args = append(args, "Description="+p.Description)
	}
	if p.Partition != "" {
		if err := ValidateIdentifier(p.Partition, "partition"); err != nil {
			return nil, err
		}
		args = append(args, "partition="+p.Partition)
	}
	if p.DefaultAccount != "" {
		if err := ValidateIdentifier(p.DefaultAccount, "default account"); err != nil {
			return nil, err
		}
		args = append(args, "DefaultAccount="+p.DefaultAccount)
	}
	if p.AdminLevel != "" {
		if err := ValidateAdminLevel(p.AdminLevel); err != nil {
			return nil, err
		}
		args = append(args, "AdminLevel="+p.AdminLevel)
	}
	if p.QOS != "" {
		if err := ValidateSlurmList(p.QOS, "QOS"); err != nil {
			return nil, err
		}
		args = append(args, "QOS="+p.QOS)
	}
	if p.DefaultQOS != "" {
		if err := ValidateIdentifier(p.DefaultQOS, "default QOS"); err != nil {
			return nil, err
		}
		args = append(args, "DefaultQOS="+p.DefaultQOS)
	}
	if p.Fairshare != "" {
		if err := ValidateFairshare(p.Fairshare); err != nil {
			return nil, err
		}
		args = append(args, "Fairshare="+p.Fairshare)
	}
	if p.MaxJobs != "" {
		if err := ValidateLimitInt(p.MaxJobs, "MaxJobs"); err != nil {
			return nil, err
		}
		args = append(args, "MaxJobs="+p.MaxJobs)
	}
	if p.MaxSubmitJobs != "" {
		if err := ValidateLimitInt(p.MaxSubmitJobs, "MaxSubmitJobs"); err != nil {
			return nil, err
		}
		args = append(args, "MaxSubmitJobs="+p.MaxSubmitJobs)
	}
	if p.GrpTRES != "" {
		if err := ValidateTRESSpec(p.GrpTRES, "GrpTRES"); err != nil {
			return nil, err
		}
		args = append(args, "GrpTRES="+p.GrpTRES)
	}
	if p.MaxTRESMins != "" {
		if err := ValidateTRESSpec(p.MaxTRESMins, "MaxTRESMins"); err != nil {
			return nil, err
		}
		args = append(args, "MaxTRESMins="+p.MaxTRESMins)
	}
	return args, nil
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

// ProjectCreate creates a Slurm account under parent=root with GrpCPUMins=0.
func (s *Service) ProjectCreate(ctx context.Context, cluster, account string) error {
	return s.ProjectCreateWithOptions(ctx, ProjectCreateOptions{
		Cluster: cluster,
		Account: account,
	})
}

// ProjectCreateWithOptions creates a Slurm account with optional hierarchy/policy metadata.
func (s *Service) ProjectCreateWithOptions(ctx context.Context, opts ProjectCreateOptions) error {
	if err := requireClusterAndAccount(opts.Cluster, opts.Account); err != nil {
		return err
	}
	parent := opts.Parent
	if parent == "" {
		parent = "root"
	} else if err := ValidateIdentifier(parent, "parent account"); err != nil {
		return err
	}
	args := []string{
		"-i", "add", "account", opts.Account,
		"cluster=" + opts.Cluster, "parent=" + parent, "GrpCPUMins=0",
	}
	args, err := appendPolicyArgs(args, policyFields{
		Org:         opts.Org,
		Description: opts.Description,
		QOS:         opts.QOS,
		DefaultQOS:  opts.DefaultQOS,
		Fairshare:   opts.Fairshare,
	})
	if err != nil {
		return err
	}
	_, _, err = s.Slurm.RunSacctmgr(ctx, args...)
	return err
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
	setArgs, err := appendPolicyArgs(nil, policyFields{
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
	if len(setArgs) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	args := []string{"-i", "modify", "account", "where", "account=" + opts.Account, "cluster=" + opts.Cluster, "set"}
	args = append(args, setArgs...)
	_, _, err = s.Slurm.RunSacctmgr(ctx, args...)
	return err
}

// ProjectSuspend freezes an account (MaxSubmitJobs=0) without wiping its balance.
func (s *Service) ProjectSuspend(ctx context.Context, cluster, account, reason string) error {
	return s.projectSetSubmitHold(ctx, cluster, account, "0", "suspend", reason)
}

// ProjectResume unfreezes a suspended account (MaxSubmitJobs=-1).
func (s *Service) ProjectResume(ctx context.Context, cluster, account, reason string) error {
	return s.projectSetSubmitHold(ctx, cluster, account, "-1", "resume", reason)
}

func (s *Service) projectSetSubmitHold(ctx context.Context, cluster, account, maxSubmit, op, reason string) error {
	if err := requireClusterAndAccount(cluster, account); err != nil {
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

	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}
	if _, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "modify", "account",
		"where", "account="+rec.Name, "cluster="+cluster,
		"set", "MaxSubmitJobs="+maxSubmit,
	); err != nil {
		return err
	}
	return recordAudit(AuditEntry{
		Op:      op,
		Cluster: cluster,
		Account: rec.Name,
		TRES:    "all",
		Reason:  reason,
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
	_, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "add", "coordinator",
		"account="+account, "names="+username,
	)
	return err
}

// ProjectCoordinatorDel removes a user as coordinator for an account.
func (s *Service) ProjectCoordinatorDel(ctx context.Context, account, username string) error {
	if err := requireFlag(account, "account"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	_, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "delete", "coordinator",
		"account="+account, "names="+username,
	)
	return err
}

// CoordinatorRow describes an account's coordinators.
type CoordinatorRow struct {
	Account      string   `json:"account"`
	Coordinators []string `json:"coordinators"`
}

// ProjectCoordinatorList lists coordinators for one or all accounts.
func (s *Service) ProjectCoordinatorList(ctx context.Context, account, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	args := []string{"-nP", "list", "accounts", "withcoordinator", "format=Account,Coordinators"}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
		args = append(args, "names="+account)
	}
	raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
	if err != nil {
		return err
	}
	var rows []CoordinatorRow
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || parts[0] == "" {
			continue
		}
		var coords []string
		for _, c := range strings.Split(parts[1], ",") {
			c = strings.TrimSpace(c)
			if c != "" {
				coords = append(coords, c)
			}
		}
		if coords == nil {
			coords = []string{}
		}
		rows = append(rows, CoordinatorRow{Account: parts[0], Coordinators: coords})
	}
	if rows == nil {
		rows = []CoordinatorRow{}
	}
	switch format {
	case "json":
		return writeJSON(out, rows)
	case "csv":
		csvRows := make([][]string, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []string{r.Account, strings.Join(r.Coordinators, ",")})
		}
		return writeCSV(out, []string{"account", "coordinators"}, csvRows)
	default:
		fmt.Fprintf(out, "%-20s %s\n", "Account", "Coordinators")
		fmt.Fprintf(out, "%s\n", strings.Repeat("-", 50))
		for _, r := range rows {
			fmt.Fprintf(out, "%-20s %s\n", r.Account, strings.Join(r.Coordinators, ","))
		}
		return nil
	}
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
	_, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "delete", "account", account,
		"cluster="+cluster, "parent="+parent,
	)
	return err
}

// ProjectListFormatted lists unique cluster/account associations with format selection.
func (s *Service) ProjectListFormatted(ctx context.Context, cluster string, verbose bool, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return err
		}
	}
	if format == "text" {
		var args []string
		if !verbose {
			args = append(args, "-n")
		}
		args = append(args, "list", "associations", "format=cluster%30,account%30")
		if cluster != "" {
			args = append(args, "cluster="+cluster)
		}
		raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
		if err != nil {
			return err
		}
		seen := make(map[string]bool)
		var lines []string
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" || seen[line] {
				continue
			}
			seen[line] = true
			lines = append(lines, line)
		}
		sort.Strings(lines)
		for _, line := range lines {
			fmt.Fprintln(out, line)
		}
		return nil
	}

	args := []string{"-nP", "list", "associations", "format=cluster,account"}
	if cluster != "" {
		args = append(args, "cluster="+cluster)
	}
	raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
	if err != nil {
		return err
	}
	type projectRow struct {
		Cluster string `json:"cluster"`
		Account string `json:"account"`
	}
	seen := make(map[string]bool)
	rows := []projectRow{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			continue
		}
		key := parts[0] + "|" + parts[1]
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, projectRow{Cluster: parts[0], Account: parts[1]})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Cluster != rows[j].Cluster {
			return rows[i].Cluster < rows[j].Cluster
		}
		return rows[i].Account < rows[j].Account
	})
	if format == "json" {
		return writeJSON(out, rows)
	}
	csvRows := make([][]string, 0, len(rows))
	for _, r := range rows {
		csvRows = append(csvRows, []string{r.Cluster, r.Account})
	}
	return writeCSV(out, []string{"cluster", "account"}, csvRows)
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
	args := []string{
		"-i", "add", "user", opts.Username,
		"account=" + opts.Account, "cluster=" + opts.Cluster,
	}
	args, err := appendPolicyArgs(args, policyFields{
		Partition:   opts.Partition,
		QOS:         opts.QOS,
		Fairshare:   opts.Fairshare,
		MaxTRESMins: opts.MaxTRESMins,
	})
	if err != nil {
		return err
	}
	if _, _, err := s.Slurm.RunSacctmgr(ctx, args...); err != nil {
		return err
	}
	if opts.SetDefault {
		_, _, err := s.Slurm.RunSacctmgr(ctx,
			"-i", "update", "users",
			"set", "DefaultAccount="+opts.Account,
			"where", "user="+opts.Username, "cluster="+opts.Cluster,
		)
		return err
	}
	return nil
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
	_, _, err := s.Slurm.RunSacctmgr(ctx,
		"-i", "delete", "user", username,
		"account="+account, "cluster="+cluster,
	)
	return err
}

func recordExpireAudit(cluster, account, tres string, beforeMins int64, reason string) error {
	var deltaHrs int64
	if beforeMins > 0 {
		deltaHrs = -minsToHrs(beforeMins)
	}
	return recordAudit(AuditEntry{
		Op:         "expire",
		Cluster:    cluster,
		Account:    account,
		TRES:       tres,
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
	if tres != "all" {
		if err := ValidateTRES(tres); err != nil {
			return err
		}
	}
	if err := verifyAuditWritable(); err != nil {
		return err
	}

	lock, err := AcquireAccountLock(cluster, account)
	if err != nil {
		return err
	}
	defer lock.Release()

	rec, err := s.readAccountRecord(ctx, cluster, account)
	if err != nil {
		return err
	}

	switch tres {
	case "cpu":
		beforeMins, set, err := parseCPULimit(rec.CPUField)
		if err != nil {
			return err
		}
		if !set {
			beforeMins = -1
		}
		if _, _, err := s.Slurm.RunSacctmgr(ctx,
			"-i", "modify", "account",
			"account="+rec.Name,
			"set", "GrpCPUMins=0",
			"where", "cluster="+cluster,
		); err != nil {
			return err
		}
		if err := s.verifyCPULimitWritten(ctx, cluster, account, 0); err != nil {
			return err
		}
		return recordExpireAudit(cluster, rec.Name, "cpu", beforeMins, reason)

	case "all":
		beforeCPU, set, err := parseCPULimit(rec.CPUField)
		if err != nil {
			return err
		}
		if !set {
			beforeCPU = -1
		}
		setArgs := []string{"GrpCPUMins=0"}
		type tresBefore struct {
			name string
			mins int64
		}
		var tresZero []string
		var zeroedTRES []tresBefore
		for _, item := range strings.Split(rec.TRESField, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			k, v, ok := strings.Cut(item, "=")
			if !ok || v == "" || v == "-1" || k == "cpu" {
				continue
			}
			if ValidateTRES(k) == nil {
				prev, err := ParseUint(v, k+" limit")
				if err != nil {
					return err
				}
				tresZero = append(tresZero, k+"=0")
				zeroedTRES = append(zeroedTRES, tresBefore{name: k, mins: prev})
			}
		}
		if len(tresZero) > 0 {
			setArgs = append(setArgs, "GrpTRESMins="+strings.Join(tresZero, ","))
		}
		args := append([]string{"-i", "modify", "account", "account=" + rec.Name, "set"}, setArgs...)
		args = append(args, "where", "cluster="+cluster)
		if _, _, err := s.Slurm.RunSacctmgr(ctx, args...); err != nil {
			return err
		}
		if err := s.verifyCPULimitWritten(ctx, cluster, account, 0); err != nil {
			return err
		}
		for _, tb := range zeroedTRES {
			if err := s.verifyTRESLimitWritten(ctx, cluster, account, tb.name, 0); err != nil {
				return err
			}
		}
		if err := recordExpireAudit(cluster, rec.Name, "cpu", beforeCPU, reason); err != nil {
			return err
		}
		for _, tb := range zeroedTRES {
			if err := recordExpireAudit(cluster, rec.Name, tb.name, tb.mins, reason); err != nil {
				return err
			}
		}
		return nil

	default:
		beforeMins := int64(-1)
		if valStr, found, err := ExtractTRES(rec.TRESField, tres); err != nil {
			return err
		} else if found && valStr != "" && valStr != "-1" {
			v, err := ParseUint(valStr, tres+" limit")
			if err != nil {
				return err
			}
			beforeMins = v
		}
		if _, _, err := s.Slurm.RunSacctmgr(ctx,
			"-i", "modify", "account",
			"account="+rec.Name,
			"set", fmt.Sprintf("GrpTRESMins=%s=0", tres),
			"where", "cluster="+cluster,
		); err != nil {
			return err
		}
		if err := s.verifyTRESLimitWritten(ctx, cluster, account, tres, 0); err != nil {
			return err
		}
		return recordExpireAudit(cluster, rec.Name, tres, beforeMins, reason)
	}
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
	args := []string{
		"-i", "add", "user",
		"cluster=" + opts.Cluster, "name=" + opts.Username, "account=" + opts.Account,
	}
	args, err := appendPolicyArgs(args, policyFields{
		DefaultAccount: opts.DefaultAccount,
		AdminLevel:     opts.AdminLevel,
		QOS:            opts.QOS,
		Fairshare:      opts.Fairshare,
	})
	if err != nil {
		return err
	}
	_, _, err = s.Slurm.RunSacctmgr(ctx, args...)
	return err
}

// UserDelete removes a user (optionally scoped to an account) from a cluster.
func (s *Service) UserDelete(ctx context.Context, cluster, account, username string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	if err := requireFlag(username, "user"); err != nil {
		return err
	}
	args := []string{"-i", "delete", "user", "where", "name=" + username, "cluster=" + cluster}
	if account != "" && account != "null" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
		args = append(args, "account="+account)
	}
	_, _, err := s.Slurm.RunSacctmgr(ctx, args...)
	return err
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
	if opts.Account != "" && opts.Account != "null" {
		if err := ValidateIdentifier(opts.Account, "account"); err != nil {
			return err
		}
	}
	setArgs, err := appendPolicyArgs(nil, policyFields{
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
	if len(setArgs) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	args := []string{"-i", "modify", "user", "where", "name=" + opts.Username, "cluster=" + opts.Cluster}
	if opts.Account != "" && opts.Account != "null" {
		args = append(args, "account="+opts.Account)
	}
	args = append(args, "set")
	args = append(args, setArgs...)
	_, _, err = s.Slurm.RunSacctmgr(ctx, args...)
	return err
}

// UserListFormatted lists users in text, json, or csv.
func (s *Service) UserListFormatted(ctx context.Context, cluster, account, username string, verbose bool, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	var args []string
	if format == "text" {
		if !verbose {
			args = append(args, "-n")
		}
	} else {
		args = append(args, "-nP")
	}
	args = append(args, "list", "users")
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return err
		}
		args = append(args, "cluster="+cluster)
	}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
		args = append(args, "DefaultAccount="+account)
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return err
		}
		args = append(args, "names="+username)
	}
	if format == "text" {
		args = append(args, "format=User,DefaultAccount%15,AdminLevel%15")
	} else {
		args = append(args, "format=User,DefaultAccount,AdminLevel")
	}
	raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
	if err != nil {
		return err
	}
	if format == "text" {
		_, err = out.Write(raw)
		return err
	}

	type userRow struct {
		User           string `json:"user"`
		DefaultAccount string `json:"default_account"`
		AdminLevel     string `json:"admin_level"`
	}
	rows := []userRow{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) >= 3 {
			rows = append(rows, userRow{
				User:           strings.TrimSpace(parts[0]),
				DefaultAccount: strings.TrimSpace(parts[1]),
				AdminLevel:     strings.TrimSpace(parts[2]),
			})
		} else if len(parts) == 2 {
			rows = append(rows, userRow{
				User:           strings.TrimSpace(parts[0]),
				DefaultAccount: strings.TrimSpace(parts[1]),
			})
		}
	}
	if format == "json" {
		return writeJSON(out, rows)
	}
	csvRows := make([][]string, 0, len(rows))
	for _, r := range rows {
		csvRows = append(csvRows, []string{r.User, r.DefaultAccount, r.AdminLevel})
	}
	return writeCSV(out, []string{"user", "default_account", "admin_level"}, csvRows)
}

// UserDefaultAccount returns the trimmed default account for a user (or current user).
func (s *Service) UserDefaultAccount(ctx context.Context, cluster, username string) (string, error) {
	if username == "" {
		username = envUsername()
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return "", err
		}
	}
	args := []string{"-nP", "list", "users"}
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return "", err
		}
		args = append(args, "withassoc", "cluster="+cluster)
	}
	args = append(args, "names="+username, "format=DefaultAccount%30")
	raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
	if err != nil {
		return "", err
	}
	firstLine := strings.SplitN(string(raw), "\n", 2)[0]
	firstField := strings.SplitN(firstLine, "|", 2)[0]
	return strings.TrimSpace(firstField), nil
}

// UserAccountFormatted prints user default account info in text, json, or csv.
func (s *Service) UserAccountFormatted(ctx context.Context, cluster, username string, verbose bool, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	if username == "" {
		username = envUsername()
	}
	if username != "" {
		if err := ValidateIdentifier(username, "user"); err != nil {
			return err
		}
	}
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return err
		}
	}
	if format != "text" {
		acct, err := s.UserDefaultAccount(ctx, cluster, username)
		if err != nil {
			return err
		}
		if format == "json" {
			return writeJSON(out, map[string]string{
				"user":            username,
				"cluster":         cluster,
				"default_account": acct,
			})
		}
		return writeCSV(out, []string{"user", "cluster", "default_account"}, [][]string{{username, cluster, acct}})
	}
	if verbose {
		args := []string{"list", "users", "withassoc"}
		if cluster != "" {
			args = append(args, "cluster="+cluster)
		}
		args = append(args, "names="+username, "format=user%30,cluster%30,DefaultAccount%30")
		raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
		if err != nil {
			return err
		}
		_, err = out.Write(raw)
		return err
	}
	acct, err := s.UserDefaultAccount(ctx, cluster, username)
	if err != nil {
		return err
	}
	if acct != "" {
		fmt.Fprintln(out, acct)
	}
	return nil
}

// Submit shows the user's balance, validates the job script against balance, and runs sbatch.
func (s *Service) Submit(ctx context.Context, scriptPath string, out, errOut io.Writer) error {
	if scriptPath == "" {
		return fmt.Errorf("must specify job script name")
	}
	if _, err := ParseSbatchFile(scriptPath); err != nil {
		return err
	}

	username := envUsername()
	fmt.Fprintf(errOut, "log: Getting balance for %s\n", username)
	_ = s.BalanceStatement(ctx, StatementOptions{}, out)

	fmt.Fprintf(errOut, "log: Checking script before submitting\n")
	ok, err := s.BalanceCheckScript(ctx, scriptPath, "", true, out, errOut)
	if err != nil || !ok {
		return fmt.Errorf("balance check failed; not submitting %s", scriptPath)
	}

	fmt.Fprintf(errOut, "log: sbatch'ing the script\n")
	stdout, stderr, err := s.Slurm.RunSbatch(ctx, scriptPath)
	_, _ = out.Write(stdout)
	_, _ = errOut.Write(stderr)
	return err
}

// ParseAllocTRESCount extracts an integer resource count for tres from a Slurm
// AllocTRES string (e.g. "billing=10,cpu=4,gres/gpu=2").
func ParseAllocTRESCount(allocTRES, tres string) (int64, error) {
	val, found, err := ExtractTRES(allocTRES, tres)
	if err != nil {
		return 0, err
	}
	if !found || val == "" {
		return 0, fmt.Errorf("job has no allocated %s in AllocTRES '%s'", tres, allocTRES)
	}
	n, err := ParseUint(val, "allocated "+tres)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("job has non-positive allocated %s (%s)", tres, val)
	}
	return n, nil
}

// RefundJobWithOptions refunds CPU, GPU, billing, or other supported TRES hours for a job with audit dedup.
func (s *Service) RefundJobWithOptions(ctx context.Context, cluster, account string, jobID int64, tres, reason string, forced bool) error {
	if jobID <= 0 {
		return fmt.Errorf("jobid must be greater than 0")
	}
	if tres == "" {
		tres = "cpu"
	}
	if err := ValidateTRES(tres); err != nil {
		return err
	}
	if account != "" {
		if err := ValidateIdentifier(account, "account"); err != nil {
			return err
		}
	}

	var sacctClusterArgs []string
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return err
		}
		sacctClusterArgs = []string{"-M", cluster}
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
	}

	jobStr := strconv.FormatInt(jobID, 10)
	var hours int64

	if tres == "cpu" {
		if account == "" {
			args := append([]string{"-X", "-P", "-n"}, sacctClusterArgs...)
			args = append(args, "--format", "account", "-j", jobStr)
			raw, _, err := s.Slurm.RunSacct(ctx, args...)
			if err != nil {
				return fmt.Errorf("failed to query sacct for jobid %d", jobID)
			}
			firstLine := strings.SplitN(string(raw), "\n", 2)[0]
			account = strings.TrimSpace(strings.SplitN(firstLine, "|", 2)[0])
			if account == "" {
				return fmt.Errorf("unable to determine account for jobid %d", jobID)
			}
		}

		args := append([]string{"-X", "-P", "-n"}, sacctClusterArgs...)
		args = append(args, "--format", "cputime", "-j", jobStr)
		raw, _, err := s.Slurm.RunSacct(ctx, args...)
		if err != nil {
			return fmt.Errorf("failed to query sacct for jobid %d", jobID)
		}
		firstLine := strings.SplitN(string(raw), "\n", 2)[0]
		cpuTimeStr := strings.TrimSpace(strings.SplitN(firstLine, "|", 2)[0])
		if cpuTimeStr == "" {
			return fmt.Errorf("jobid %d not found or has no CPUTime", jobID)
		}

		hours, err = ParseSlurmTimeToHours(cpuTimeStr)
		if err != nil {
			return fmt.Errorf("failed to calculate hours from CPUTime '%s'", cpuTimeStr)
		}
	} else {
		// Single sacct query for non-CPU TRES refunds (gres/gpu, billing)
		args := append([]string{"-X", "-P", "-n"}, sacctClusterArgs...)
		args = append(args, "--format", "Account,AllocTRES,Elapsed", "-j", jobStr)
		raw, _, err := s.Slurm.RunSacct(ctx, args...)
		if err != nil {
			return fmt.Errorf("failed to query sacct for jobid %d", jobID)
		}
		firstLine := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
		parts := strings.Split(firstLine, "|")
		if len(parts) < 3 || firstLine == "" {
			return fmt.Errorf("jobid %d not found or has no accounting record", jobID)
		}
		if account == "" {
			account = strings.TrimSpace(parts[0])
			if account == "" {
				return fmt.Errorf("unable to determine account for jobid %d", jobID)
			}
		}
		tresCount, err := ParseAllocTRESCount(parts[1], tres)
		if err != nil {
			return fmt.Errorf("jobid %d: %w", jobID, err)
		}
		elapsedSecs, err := ParseSlurmTimeToSeconds(strings.TrimSpace(parts[2]))
		if err != nil {
			return fmt.Errorf("failed to parse Elapsed '%s' for jobid %d", parts[2], jobID)
		}
		totalTRESSecs, err := safeMul(tresCount, elapsedSecs)
		if err != nil {
			return err
		}
		if totalTRESSecs > MaxInt-1800 {
			return fmt.Errorf("refund time overflows safe range for jobid %d", jobID)
		}
		hours = (totalTRESSecs + 1800) / 3600
		if hours == 0 {
			hours = 1
		}
	}

	_, _, err := s.depositCore(ctx, cluster, account, strconv.FormatInt(hours, 10), tres, "refund", jobID, reason, forced)
	return err
}

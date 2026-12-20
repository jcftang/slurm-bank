package slurm

import (
	"context"
	"strings"
)

// Config captures the subset of `scontrol show config` state that sbank enforces.
type Config struct {
	ClusterName              string
	PriorityType             string
	AccountingStorageTRES    []string
	AccountingStorageEnforce []string
}

// HasTRES reports whether tres appears in AccountingStorageTRES (exact lowercased match).
func (c Config) HasTRES(tres string) bool {
	want := strings.ToLower(strings.TrimSpace(tres))
	for _, item := range c.AccountingStorageTRES {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return true
		}
	}
	return false
}

// EnforcesLimits reports whether AccountingStorageEnforce enables limit enforcement
// (limits, safe, or all).
func (c Config) EnforcesLimits() bool {
	for _, item := range c.AccountingStorageEnforce {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "limits", "safe", "all":
			return true
		}
	}
	return false
}

// Account is an account-level Slurm association record from sacctmgr.
// CPULimitField and TRESLimitsField preserve raw Slurm strings so internal/bank's
// TRES module owns sentinel ("", "-1") and duplicate-key validation in one place.
type Account struct {
	Name            string
	ParentName      string
	AssocID         int64
	CPULimitField   string
	TRESLimitsField string
}

// LimitUpdate describes a single TRES limit mutation (minutes) on an account.
type LimitUpdate struct {
	TRES string
	Mins int64
}

// ShareState holds the live sshare row for a single account association.
// Fields remain raw Slurm strings so internal/bank's TRES module owns parsing.
type ShareState struct {
	AssocID     int64
	LimitsField string
	RawField    string
	RunField    string
}

// UsageQuery configures a live sshare usage lookup.
type UsageQuery struct {
	Cluster       string
	Accounts      []string
	User          string // when non-empty, passes -u <user>; otherwise -a
	TRES          string
	ShowCommitted bool
}

// HistoryQuery configures a historical sreport usage lookup.
type HistoryQuery struct {
	Cluster   string
	Accounts  []string
	StartDate string
	EndDate   string
	TRES      string
}

// UsageRow is a normalized usage entry whose quantities are always in minutes.
type UsageRow struct {
	Account  string // uppercased
	User     string // empty for account-level row
	UsedMins int64
	RunMins  int64
}

// AccountUser is a cluster account/user association pair.
type AccountUser struct {
	Account string // uppercased
	User    string
}

// ClusterCores is a parsed core count entry from sinfo -o %C.
type ClusterCores struct {
	Cluster string
	Cores   int64
}

// BillingWeight captures TRESBillingWeights for a Slurm partition.
type BillingWeight struct {
	Cluster   string
	Partition string
	Default   bool
	Spec      string
	Weights   map[string]float64
}

// CoordinatorRow describes an account's coordinators.
type CoordinatorRow struct {
	Account      string   `json:"account"`
	Coordinators []string `json:"coordinators"`
}

// ProjectRow is a unique cluster/account association entry.
type ProjectRow struct {
	Cluster string `json:"cluster"`
	Account string `json:"account"`
}

// UserRow describes a Slurm user record.
type UserRow struct {
	User           string `json:"user"`
	DefaultAccount string `json:"default_account"`
	AdminLevel     string `json:"admin_level"`
}

// PolicyFields holds optional Slurm account/user policy attributes.
type PolicyFields struct {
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

// CreateAccountOptions configures account creation in slurmdbd.
type CreateAccountOptions struct {
	Cluster string
	Account string
	Parent  string
	Policy  PolicyFields
}

// ModifyAccountOptions configures account modification in slurmdbd.
type ModifyAccountOptions struct {
	Cluster string
	Account string
	Policy  PolicyFields
}

// AddProjectUserOptions configures adding a user association to an account.
type AddProjectUserOptions struct {
	Cluster    string
	Account    string
	Username   string
	SetDefault bool
	Policy     PolicyFields
}

// CreateUserOptions configures user creation in slurmdbd.
type CreateUserOptions struct {
	Cluster  string
	Account  string
	Username string
	Policy   PolicyFields
}

// ModifyUserOptions configures user modification in slurmdbd.
type ModifyUserOptions struct {
	Cluster  string
	Account  string
	Username string
	Policy   PolicyFields
}

// ListUsersOptions configures user listing in slurmdbd.
type ListUsersOptions struct {
	Cluster    string
	Account    string
	Username   string
	Verbose    bool
	PipeFormat bool
}

// Backend is the domain seam between internal/bank and Slurm.
// All implementations hide Slurm CLI flags, pipe-delimited parsing, CLUSTER:
// header filtering, seconds-to-minutes normalization, and stderr handling.
type Backend interface {
	// Config & cluster queries
	LocalCluster(ctx context.Context) (string, error)
	ClusterConfig(ctx context.Context, cluster string) (Config, error)
	ListClusters(ctx context.Context) ([]string, error)
	ClusterTRES(ctx context.Context, cluster string) (string, error)
	CreateCluster(ctx context.Context, cluster string) error
	DeleteCluster(ctx context.Context, cluster string) error
	NodeCPURange(ctx context.Context, cluster string) (minCPUs, maxCPUs int64, err error)
	PartitionCores(ctx context.Context, cluster, partition string) ([]ClusterCores, error)
	PartitionBillingWeights(ctx context.Context, cluster, partition string) ([]BillingWeight, error)

	// Associations & limits
	AccountRecord(ctx context.Context, cluster, account string) (Account, error)
	SetAccountLimits(ctx context.Context, cluster, account string, updates []LimitUpdate) error
	AccountLimits(ctx context.Context, cluster, tres string) (map[string]string, error)
	AccountUsers(ctx context.Context, cluster, account, user string) ([]AccountUser, error)

	// Usage (minutes-normalized)
	LiveShareState(ctx context.Context, cluster, account string, assocID int64) (ShareState, error)
	LiveUsage(ctx context.Context, q UsageQuery) ([]UsageRow, error)
	HistoricalUsage(ctx context.Context, q HistoryQuery) ([]UsageRow, error)

	// Project & coordinator admin
	CreateAccount(ctx context.Context, opts CreateAccountOptions) error
	ModifyAccount(ctx context.Context, opts ModifyAccountOptions) error
	DeleteAccount(ctx context.Context, cluster, account, parent string) error
	SetSubmitHold(ctx context.Context, cluster, account string, maxSubmitJobs int) error
	ListAccounts(ctx context.Context, cluster string, verbose, pipeFormat bool) ([]ProjectRow, string, error)
	AddCoordinator(ctx context.Context, account, username string) error
	DeleteCoordinator(ctx context.Context, account, username string) error
	ListCoordinators(ctx context.Context, account string) ([]CoordinatorRow, error)
	AddProjectUser(ctx context.Context, opts AddProjectUserOptions) error
	DeleteProjectUser(ctx context.Context, cluster, account, username string) error

	// User admin
	CreateUser(ctx context.Context, opts CreateUserOptions) error
	ModifyUser(ctx context.Context, opts ModifyUserOptions) error
	DeleteUser(ctx context.Context, cluster, account, username string) error
	ListUsers(ctx context.Context, opts ListUsersOptions) ([]UserRow, string, error)
	DefaultAccount(ctx context.Context, cluster, username string) (string, error)
	DefaultAccountVerbose(ctx context.Context, cluster, username string) (string, error)

	// Jobs
	JobCPUTime(ctx context.Context, cluster, account string, jobID int64) (resolvedAccount, cpuTime string, err error)
	JobTRESElapsed(ctx context.Context, cluster, account string, jobID int64) (resolvedAccount, allocTRES, elapsed string, err error)
	SubmitBatch(ctx context.Context, scriptPath string) (stdout, stderr []byte, err error)
}

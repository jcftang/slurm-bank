package slurm

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// FakeAccount stores in-memory account state for FakeSlurm.
type FakeAccount struct {
	Name          string
	ParentName    string
	AssocID       int64
	CPULimit      string // "" or "-1" means unset
	TRESLimits    map[string]string
	ShareLimits   map[string]string // optional override to simulate db/slurmctld drift
	TRESRawMins   map[string]int64
	TRESRunMins   map[string]int64
	CPURawMins    int64
	CPURunMins    int64
	Users         map[string]FakeUserUsage
	MaxSubmitJobs int
	Coordinators  []string
	Policy        PolicyFields
}

// FakeUserUsage stores per-user usage in minutes on an account.
type FakeUserUsage struct {
	CPURawMins  int64
	TRESRawMins map[string]int64
}

// FakeJob stores in-memory sacct job accounting data.
type FakeJob struct {
	Account   string
	CPUTime   string
	AllocTRES string
	Elapsed   string
}

// FakeSlurm is an in-memory, thread-safe Backend adapter with fault-injection
// hooks for hermetic unit tests across internal/bank and internal/cli.
type FakeSlurm struct {
	mu sync.Mutex

	LocalClusterName string
	Configs          map[string]Config
	ClusterTRESMap   map[string]string
	NodeCPUs         map[string][]int64
	Cores            map[string][]ClusterCores
	Billing          map[string][]BillingWeight
	Accounts         map[string]map[string]*FakeAccount // cluster -> lower(acct) -> *FakeAccount
	Users            map[string]UserRow
	DefaultAccts     map[string]string // "cluster|user" or "user" -> account
	Jobs             map[string]map[int64]FakeJob
	History          map[string][]UsageRow

	// Fault-injection hooks
	FailNextModify     error
	IgnoreNextModify   bool
	WriteUnsetOnModify bool
	FailShare          error
	FailScontrol       error
	FailSinfo          error
	FailSacct          error
	BeforeSecondRead   func(cluster, account string)
	BeforeRead         func(op, cluster, account string, count int)
	SubmitFunc         func(scriptPath string) ([]byte, []byte, error)

	readCounts map[string]int
	Calls      []string
}

var _ Backend = (*FakeSlurm)(nil)

// NewFakeSlurm constructs an initialized FakeSlurm with empty state maps.
func NewFakeSlurm() *FakeSlurm {
	return &FakeSlurm{
		Configs:        make(map[string]Config),
		ClusterTRESMap: make(map[string]string),
		NodeCPUs:       make(map[string][]int64),
		Cores:          make(map[string][]ClusterCores),
		Billing:        make(map[string][]BillingWeight),
		Accounts:       make(map[string]map[string]*FakeAccount),
		Users:          make(map[string]UserRow),
		DefaultAccts:   make(map[string]string),
		Jobs:           make(map[string]map[int64]FakeJob),
		History:        make(map[string][]UsageRow),
		readCounts:     make(map[string]int),
	}
}

func (f *FakeSlurm) record(call string) {
	f.Calls = append(f.Calls, call)
}

func (f *FakeSlurm) ensureClusterAccounts(cluster string) map[string]*FakeAccount {
	if f.Accounts == nil {
		f.Accounts = make(map[string]map[string]*FakeAccount)
	}
	m := f.Accounts[cluster]
	if m == nil {
		m = make(map[string]*FakeAccount)
		f.Accounts[cluster] = m
	}
	return m
}

// AddAccount seeds an account in FakeSlurm.
func (f *FakeSlurm) AddAccount(cluster string, acct *FakeAccount) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if acct.TRESLimits == nil {
		acct.TRESLimits = make(map[string]string)
	}
	if acct.TRESRawMins == nil {
		acct.TRESRawMins = make(map[string]int64)
	}
	if acct.TRESRunMins == nil {
		acct.TRESRunMins = make(map[string]int64)
	}
	if acct.Users == nil {
		acct.Users = make(map[string]FakeUserUsage)
	}
	f.ensureClusterAccounts(cluster)[strings.ToLower(acct.Name)] = acct
}

// GetAccount returns a snapshot copy of an account's state (ok=false if missing).
func (f *FakeSlurm) GetAccount(cluster, account string) (FakeAccount, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.Accounts[cluster]
	if m == nil {
		return FakeAccount{}, false
	}
	a := m[strings.ToLower(account)]
	if a == nil {
		return FakeAccount{}, false
	}
	cp := *a
	cp.TRESLimits = copyStringMap(a.TRESLimits)
	if a.ShareLimits != nil {
		cp.ShareLimits = copyStringMap(a.ShareLimits)
	}
	cp.TRESRawMins = copyInt64Map(a.TRESRawMins)
	cp.TRESRunMins = copyInt64Map(a.TRESRunMins)
	return cp, true
}

func copyStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func copyInt64Map(src map[string]int64) map[string]int64 {
	dst := make(map[string]int64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func formatTRESMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

func formatTRESIntMap(m map[string]int64) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if v != 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ",")
}

func (f *FakeSlurm) fireReadHook(op, cluster, account string) {
	if f.readCounts == nil {
		f.readCounts = make(map[string]int)
	}
	key := op + "|" + cluster + "|" + strings.ToLower(account)
	f.readCounts[key]++
	n := f.readCounts[key]
	if f.BeforeRead != nil {
		hook := f.BeforeRead
		f.mu.Unlock()
		hook(op, cluster, account, n)
		f.mu.Lock()
	}
	if n == 2 && f.BeforeSecondRead != nil {
		hook := f.BeforeSecondRead
		f.mu.Unlock()
		hook(cluster, account)
		f.mu.Lock()
	}
}

func (f *FakeSlurm) LocalCluster(_ context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("LocalCluster")
	if f.FailScontrol != nil {
		return "", f.FailScontrol
	}
	if f.LocalClusterName == "" {
		return "", fmt.Errorf("unable to determine local cluster")
	}
	return f.LocalClusterName, nil
}

func (f *FakeSlurm) ClusterConfig(_ context.Context, cluster string) (Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ClusterConfig " + cluster)
	if f.FailScontrol != nil {
		return Config{}, f.FailScontrol
	}
	cfg, ok := f.Configs[cluster]
	if !ok {
		return Config{}, fmt.Errorf("unable to read slurm.conf state from cluster %s", cluster)
	}
	return cfg, nil
}

func (f *FakeSlurm) ListClusters(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListClusters")
	out := make([]string, 0, len(f.ClusterTRESMap))
	for c := range f.ClusterTRESMap {
		out = append(out, c)
	}
	sort.Strings(out)
	return out, nil
}

func (f *FakeSlurm) ClusterTRES(_ context.Context, cluster string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ClusterTRES " + cluster)
	t, ok := f.ClusterTRESMap[cluster]
	if !ok {
		return "", fmt.Errorf("expected exactly one cluster record for %s; found 0", cluster)
	}
	return t, nil
}

func (f *FakeSlurm) CreateCluster(_ context.Context, cluster string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreateCluster " + cluster)
	f.ClusterTRESMap[cluster] = "cpu=1"
	return nil
}

func (f *FakeSlurm) DeleteCluster(_ context.Context, cluster string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteCluster " + cluster)
	delete(f.ClusterTRESMap, cluster)
	return nil
}

func (f *FakeSlurm) NodeCPURange(_ context.Context, cluster string) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("NodeCPURange " + cluster)
	if f.FailSinfo != nil {
		return 0, 0, f.FailSinfo
	}
	cpus := f.NodeCPUs[cluster]
	if len(cpus) == 0 {
		return 0, 0, fmt.Errorf("unable to determine integer CPUs per node from sinfo output: ")
	}
	minC, maxC := cpus[0], cpus[0]
	for _, c := range cpus[1:] {
		if c < minC {
			minC = c
		}
		if c > maxC {
			maxC = c
		}
	}
	return minC, maxC, nil
}

func (f *FakeSlurm) PartitionCores(_ context.Context, cluster, partition string) ([]ClusterCores, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("PartitionCores " + cluster + " " + partition)
	if f.FailSinfo != nil {
		return nil, f.FailSinfo
	}
	rows := f.Cores[cluster]
	out := make([]ClusterCores, len(rows))
	copy(out, rows)
	return out, nil
}

func (f *FakeSlurm) PartitionBillingWeights(_ context.Context, cluster, partition string) ([]BillingWeight, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("PartitionBillingWeights " + cluster + " " + partition)
	if f.FailScontrol != nil {
		return nil, f.FailScontrol
	}
	all := f.Billing[cluster]
	out := []BillingWeight{}
	for _, r := range all {
		if partition == "" || strings.EqualFold(r.Partition, partition) {
			cp := r
			if len(r.Weights) > 0 {
				cp.Weights = make(map[string]float64, len(r.Weights))
				for k, v := range r.Weights {
					cp.Weights[k] = v
				}
			} else if cp.Spec != "" {
				cp.Weights = parseBillingWeightSpec(cp.Spec)
			} else {
				cp.Weights = make(map[string]float64)
			}
			out = append(out, cp)
		}
	}
	return out, nil
}

func (f *FakeSlurm) AccountRecord(_ context.Context, cluster, account string) (Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AccountRecord " + cluster + " " + account)
	m := f.Accounts[cluster]
	a := m[strings.ToLower(account)]
	if a == nil {
		return Account{}, fmt.Errorf("expected exactly one account-level association for %s on %s; found 0", account, cluster)
	}
	rec := Account{
		Name:            a.Name,
		ParentName:      a.ParentName,
		AssocID:         a.AssocID,
		CPULimitField:   a.CPULimit,
		TRESLimitsField: formatTRESMap(a.TRESLimits),
	}
	f.fireReadHook("AccountRecord", cluster, account)
	return rec, nil
}

func (f *FakeSlurm) SetAccountLimits(_ context.Context, cluster, account string, updates []LimitUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("SetAccountLimits %s %s %+v", cluster, account, updates))
	if f.FailNextModify != nil {
		err := f.FailNextModify
		f.FailNextModify = nil
		return err
	}
	if f.IgnoreNextModify {
		f.IgnoreNextModify = false
		return nil
	}
	a := f.ensureClusterAccounts(cluster)[strings.ToLower(account)]
	if a == nil {
		return fmt.Errorf("failed to update limit for account %s", account)
	}
	if a.TRESLimits == nil {
		a.TRESLimits = make(map[string]string)
	}
	for _, u := range updates {
		val := strconv.FormatInt(u.Mins, 10)
		if f.WriteUnsetOnModify {
			val = ""
		}
		if u.TRES == "cpu" {
			a.CPULimit = val
		} else {
			if val == "" {
				delete(a.TRESLimits, u.TRES)
			} else {
				a.TRESLimits[u.TRES] = val
			}
		}
	}
	f.WriteUnsetOnModify = false
	return nil
}

func (f *FakeSlurm) AccountLimits(_ context.Context, cluster, tres string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AccountLimits " + cluster + " " + tres)
	out := make(map[string]string)
	for _, a := range f.Accounts[cluster] {
		key := strings.ToUpper(a.Name)
		if tres == "cpu" || tres == "" {
			out[key] = a.CPULimit
		} else {
			out[key] = formatTRESMap(a.TRESLimits)
		}
	}
	return out, nil
}

func (f *FakeSlurm) AccountUsers(_ context.Context, cluster, account, user string) ([]AccountUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AccountUsers " + cluster + " " + account + " " + user)
	var rows []AccountUser
	for _, a := range f.Accounts[cluster] {
		if account != "" && !strings.EqualFold(a.Name, account) {
			continue
		}
		for u := range a.Users {
			if user != "" && u != user {
				continue
			}
			rows = append(rows, AccountUser{Account: strings.ToUpper(a.Name), User: u})
		}
	}
	return rows, nil
}

func (f *FakeSlurm) LiveShareState(_ context.Context, cluster, account string, assocID int64) (ShareState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("LiveShareState %s %s %d", cluster, account, assocID))
	if f.FailShare != nil {
		return ShareState{}, f.FailShare
	}
	a := f.Accounts[cluster][strings.ToLower(account)]
	if a == nil || a.AssocID != assocID {
		return ShareState{}, fmt.Errorf("expected one live sshare row for account association %d (%s); found 0", assocID, account)
	}
	limits := a.TRESLimits
	if a.ShareLimits != nil {
		limits = a.ShareLimits
	}
	st := ShareState{
		AssocID:     a.AssocID,
		LimitsField: formatTRESMap(limits),
		RawField:    formatTRESIntMap(a.TRESRawMins),
		RunField:    formatTRESIntMap(a.TRESRunMins),
	}
	f.fireReadHook("LiveShareState", cluster, account)
	return st, nil
}

func (f *FakeSlurm) LiveUsage(_ context.Context, q UsageQuery) ([]UsageRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("LiveUsage " + q.Cluster)
	if len(q.Accounts) == 0 {
		return nil, fmt.Errorf("Unable to run sshare as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
	}
	if f.FailShare != nil {
		return nil, f.FailShare
	}
	tres := q.TRES
	if tres == "" {
		tres = "cpu"
	}
	want := make(map[string]bool, len(q.Accounts))
	for _, a := range q.Accounts {
		want[strings.ToUpper(a)] = true
	}
	var rows []UsageRow
	for _, a := range f.Accounts[q.Cluster] {
		up := strings.ToUpper(a.Name)
		if !want[up] {
			continue
		}
		var used, run int64
		if tres == "cpu" {
			used = a.CPURawMins
			run = a.CPURunMins
		} else {
			used = a.TRESRawMins[tres]
			run = a.TRESRunMins[tres]
		}
		rows = append(rows, UsageRow{Account: up, UsedMins: used, RunMins: run})
		for u, uu := range a.Users {
			if q.User != "" && u != q.User {
				continue
			}
			var uUsed int64
			if tres == "cpu" {
				uUsed = uu.CPURawMins
			} else if uu.TRESRawMins != nil {
				uUsed = uu.TRESRawMins[tres]
			}
			rows = append(rows, UsageRow{Account: up, User: u, UsedMins: uUsed})
		}
	}
	return rows, nil
}

func (f *FakeSlurm) HistoricalUsage(_ context.Context, q HistoryQuery) ([]UsageRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("HistoricalUsage " + q.Cluster)
	if len(q.Accounts) == 0 {
		return nil, fmt.Errorf("Unable to run sreport as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
	}
	rows := f.History[q.Cluster]
	out := make([]UsageRow, len(rows))
	copy(out, rows)
	return out, nil
}

func (f *FakeSlurm) CreateAccount(_ context.Context, opts CreateAccountOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreateAccount " + opts.Cluster + " " + opts.Account)
	parent := opts.Parent
	if parent == "" {
		parent = "root"
	}
	m := f.ensureClusterAccounts(opts.Cluster)
	m[strings.ToLower(opts.Account)] = &FakeAccount{
		Name:        opts.Account,
		ParentName:  parent,
		AssocID:     int64(len(m) + 1),
		CPULimit:    "0",
		TRESLimits:  make(map[string]string),
		TRESRawMins: make(map[string]int64),
		TRESRunMins: make(map[string]int64),
		Users:       make(map[string]FakeUserUsage),
		Policy:      opts.Policy,
	}
	return nil
}

func (f *FakeSlurm) ModifyAccount(_ context.Context, opts ModifyAccountOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ModifyAccount " + opts.Cluster + " " + opts.Account)
	if len(appendPolicyArgs(nil, opts.Policy)) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	a := f.ensureClusterAccounts(opts.Cluster)[strings.ToLower(opts.Account)]
	if a == nil {
		return fmt.Errorf("account %s not found", opts.Account)
	}
	a.Policy = opts.Policy
	return nil
}

func (f *FakeSlurm) DeleteAccount(_ context.Context, cluster, account, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteAccount " + cluster + " " + account)
	delete(f.ensureClusterAccounts(cluster), strings.ToLower(account))
	return nil
}

func (f *FakeSlurm) SetSubmitHold(_ context.Context, cluster, account string, maxSubmitJobs int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("SetSubmitHold %s %s %d", cluster, account, maxSubmitJobs))
	a := f.ensureClusterAccounts(cluster)[strings.ToLower(account)]
	if a == nil {
		return fmt.Errorf("account %s not found", account)
	}
	a.MaxSubmitJobs = maxSubmitJobs
	return nil
}

func (f *FakeSlurm) ListAccounts(_ context.Context, cluster string, _, pipeFormat bool) ([]ProjectRow, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListAccounts " + cluster)
	var rows []ProjectRow
	for c, m := range f.Accounts {
		if cluster != "" && c != cluster {
			continue
		}
		for _, a := range m {
			rows = append(rows, ProjectRow{Cluster: c, Account: a.Name})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Cluster != rows[j].Cluster {
			return rows[i].Cluster < rows[j].Cluster
		}
		return rows[i].Account < rows[j].Account
	})
	if pipeFormat {
		return rows, "", nil
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%30s %30s\n", r.Cluster, r.Account)
	}
	return nil, b.String(), nil
}

func (f *FakeSlurm) AddCoordinator(_ context.Context, account, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AddCoordinator " + account + " " + username)
	for _, m := range f.Accounts {
		if a := m[strings.ToLower(account)]; a != nil {
			a.Coordinators = append(a.Coordinators, username)
		}
	}
	return nil
}

func (f *FakeSlurm) DeleteCoordinator(_ context.Context, account, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteCoordinator " + account + " " + username)
	for _, m := range f.Accounts {
		if a := m[strings.ToLower(account)]; a != nil {
			var next []string
			for _, c := range a.Coordinators {
				if c != username {
					next = append(next, c)
				}
			}
			a.Coordinators = next
		}
	}
	return nil
}

func (f *FakeSlurm) ListCoordinators(_ context.Context, account string) ([]CoordinatorRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListCoordinators " + account)
	rows := []CoordinatorRow{}
	for _, m := range f.Accounts {
		for _, a := range m {
			if account != "" && !strings.EqualFold(a.Name, account) {
				continue
			}
			coords := append([]string{}, a.Coordinators...)
			if coords == nil {
				coords = []string{}
			}
			rows = append(rows, CoordinatorRow{Account: a.Name, Coordinators: coords})
		}
	}
	return rows, nil
}

func (f *FakeSlurm) AddProjectUser(_ context.Context, opts AddProjectUserOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("AddProjectUser " + opts.Cluster + " " + opts.Account + " " + opts.Username)
	a := f.ensureClusterAccounts(opts.Cluster)[strings.ToLower(opts.Account)]
	if a != nil {
		if a.Users == nil {
			a.Users = make(map[string]FakeUserUsage)
		}
		a.Users[opts.Username] = FakeUserUsage{}
	}
	if opts.SetDefault {
		f.DefaultAccts[opts.Cluster+"|"+opts.Username] = opts.Account
	}
	return nil
}

func (f *FakeSlurm) DeleteProjectUser(_ context.Context, cluster, account, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteProjectUser " + cluster + " " + account + " " + username)
	if a := f.Accounts[cluster][strings.ToLower(account)]; a != nil {
		delete(a.Users, username)
	}
	return nil
}

func (f *FakeSlurm) CreateUser(_ context.Context, opts CreateUserOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreateUser " + opts.Cluster + " " + opts.Username)
	def := opts.Policy.DefaultAccount
	if def == "" {
		def = opts.Account
	}
	f.Users[opts.Username] = UserRow{User: opts.Username, DefaultAccount: def, AdminLevel: opts.Policy.AdminLevel}
	f.DefaultAccts[opts.Cluster+"|"+opts.Username] = def
	return nil
}

func (f *FakeSlurm) ModifyUser(_ context.Context, opts ModifyUserOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ModifyUser " + opts.Cluster + " " + opts.Username)
	if len(appendPolicyArgs(nil, opts.Policy)) == 0 {
		return fmt.Errorf("no modification fields specified")
	}
	u := f.Users[opts.Username]
	u.User = opts.Username
	if opts.Policy.DefaultAccount != "" {
		u.DefaultAccount = opts.Policy.DefaultAccount
	}
	if opts.Policy.AdminLevel != "" {
		u.AdminLevel = opts.Policy.AdminLevel
	}
	f.Users[opts.Username] = u
	return nil
}

func (f *FakeSlurm) DeleteUser(_ context.Context, cluster, _, username string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteUser " + cluster + " " + username)
	delete(f.Users, username)
	return nil
}

func (f *FakeSlurm) ListUsers(_ context.Context, opts ListUsersOptions) ([]UserRow, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListUsers " + opts.Cluster)
	rows := []UserRow{}
	for _, u := range f.Users {
		if opts.Username != "" && u.User != opts.Username {
			continue
		}
		if opts.Account != "" && u.DefaultAccount != opts.Account {
			continue
		}
		rows = append(rows, u)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].User < rows[j].User })
	if opts.PipeFormat {
		return rows, "", nil
	}
	var b strings.Builder
	for _, u := range rows {
		fmt.Fprintf(&b, "%s %15s %15s\n", u.User, u.DefaultAccount, u.AdminLevel)
	}
	return nil, b.String(), nil
}

func (f *FakeSlurm) DefaultAccount(_ context.Context, cluster, username string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DefaultAccount " + cluster + " " + username)
	if cluster != "" {
		if v, ok := f.DefaultAccts[cluster+"|"+username]; ok {
			return v, nil
		}
	}
	return f.DefaultAccts[username], nil
}

func (f *FakeSlurm) DefaultAccountVerbose(_ context.Context, cluster, username string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DefaultAccountVerbose " + cluster + " " + username)
	acct := f.DefaultAccts[cluster+"|"+username]
	if acct == "" {
		acct = f.DefaultAccts[username]
	}
	return fmt.Sprintf("%30s %30s %30s\n", username, cluster, acct), nil
}

func (f *FakeSlurm) JobCPUTime(_ context.Context, cluster, account string, jobID int64) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("JobCPUTime %s %d", cluster, jobID))
	if f.FailSacct != nil {
		return "", "", f.FailSacct
	}
	j, ok := f.Jobs[cluster][jobID]
	if !ok {
		if account == "" {
			return "", "", fmt.Errorf("unable to determine account for jobid %d", jobID)
		}
		return "", "", fmt.Errorf("jobid %d not found or has no CPUTime", jobID)
	}
	if account == "" {
		if j.Account == "" {
			return "", "", fmt.Errorf("unable to determine account for jobid %d", jobID)
		}
		account = j.Account
	}
	if j.CPUTime == "" {
		return "", "", fmt.Errorf("jobid %d not found or has no CPUTime", jobID)
	}
	return account, j.CPUTime, nil
}

func (f *FakeSlurm) JobTRESElapsed(_ context.Context, cluster, account string, jobID int64) (string, string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(fmt.Sprintf("JobTRESElapsed %s %d", cluster, jobID))
	if f.FailSacct != nil {
		return "", "", "", f.FailSacct
	}
	j, ok := f.Jobs[cluster][jobID]
	if !ok {
		return "", "", "", fmt.Errorf("jobid %d not found or has no accounting record", jobID)
	}
	if account == "" {
		if j.Account == "" {
			return "", "", "", fmt.Errorf("unable to determine account for jobid %d", jobID)
		}
		account = j.Account
	}
	return account, j.AllocTRES, j.Elapsed, nil
}

func (f *FakeSlurm) SubmitBatch(_ context.Context, scriptPath string) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SubmitBatch " + scriptPath)
	if f.SubmitFunc != nil {
		return f.SubmitFunc(scriptPath)
	}
	return []byte("Submitted batch job 4242\n"), nil, nil
}

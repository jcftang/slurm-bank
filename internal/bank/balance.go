package bank

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jcftang/slurm-bank/internal/slurm"
)

var (
	reYYYYMMDD = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reNumber   = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
)

// StatementOptions configures sbank balance statement.
type StatementOptions struct {
	Cluster       string
	Account       string // -a
	RawAccount    string // -b
	User          string // -u
	StartDate     string // -s yyyy-mm-dd
	EndDate       string // -e yyyy-mm-dd
	All           bool   // -A
	UserOnly      bool   // -U
	ShowCommitted bool   // --committed
	TRES          string // -r cpu|gres/gpu|gres/gpu:<model>|billing|node|license/<name>
}

// BalanceUser is a user entry in a balance report.
type BalanceUser struct {
	User    string `json:"user"`
	Usage   int64  `json:"usage"`
	Current bool   `json:"current"`
}

// BalanceAccount is an account entry in a balance report.
type BalanceAccount struct {
	Account            string        `json:"account"`
	Usage              int64         `json:"usage"`
	Limit              *int64        `json:"limit,omitempty"`
	Available          *int64        `json:"available,omitempty"`
	Running            *int64        `json:"running,omitempty"`
	EffectiveAvailable *int64        `json:"effective_available,omitempty"`
	Users              []BalanceUser `json:"users"`
}

// BalanceReport is the typed result returned by Service.BalanceStatement.
// Layout metadata fields are ignored during JSON encoding so serialized JSON
// matches the legacy schema exactly.
type BalanceReport struct {
	Cluster       string           `json:"cluster"`
	TRES          string           `json:"tres"`
	Unit          string           `json:"unit"`
	Historical    bool             `json:"historical,omitempty"`
	StartDate     string           `json:"start_date,omitempty"`
	EndDate       string           `json:"end_date,omitempty"`
	Accounts      []BalanceAccount `json:"accounts"`
	Raw           bool             `json:"-"`
	RawAccount    string           `json:"-"`
	RawAvailable  *int64           `json:"-"`
	ShowCommitted bool             `json:"-"`
	MultipleUsers bool             `json:"-"`
	MultipleAccs  bool             `json:"-"`
	CurrentUser   string           `json:"-"`
}

// RawBalanceResult is the typed result of a single-account raw balance query.
type RawBalanceResult struct {
	Cluster   string `json:"cluster"`
	Account   string `json:"account"`
	TRES      string `json:"tres"`
	Unit      string `json:"unit"`
	Available *int64 `json:"available"`
}

// BalanceCheckRequest configures Service.BalanceRequest.
type BalanceCheckRequest struct {
	Cluster        string
	Account        string
	TRES           string
	RequestedHours int64
}

// BalanceCheckResult is the typed result of Service.BalanceRequest and
// Service.BalanceCheckScript.
type BalanceCheckResult struct {
	Cluster         string   `json:"cluster"`
	Account         string   `json:"account"`
	TRES            string   `json:"tres"`
	CurrentBalance  int64    `json:"current_balance"`
	RequestedHours  int64    `json:"requested_hours"`
	ExpectedBalance int64    `json:"expected_balance"`
	Sufficient      bool     `json:"sufficient"`
	Warnings        []string `json:"-"`
}

func minsToHrs(mins int64) int64 {
	if mins == 0 {
		return 0
	}
	return int64(math.Round(float64(mins) / 60.0))
}

func roundFloatStr(s string) int64 {
	if !reNumber.MatchString(s) {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(f))
}

type statementReq struct {
	cluster         string
	tres            TRES
	accountName     string
	thisUser        string
	showAllUsers    bool
	showAllAccs     bool
	showUnformatted bool
	showCommitted   bool
	useSreport      bool
	sreportStart    string
	sreportEnd      string
}

func (s *Service) normalizeStatementRequest(ctx context.Context, opts StatementOptions) (statementReq, error) {
	t, err := ParseTRES(opts.TRES)
	if err != nil {
		return statementReq{}, err
	}
	req := statementReq{
		tres:          t,
		showAllUsers:  true,
		showCommitted: opts.ShowCommitted,
	}

	if opts.Cluster != "" {
		if err := ValidateStrictIdentifier(opts.Cluster, "cluster name"); err != nil {
			return statementReq{}, err
		}
		req.cluster = opts.Cluster
	}

	if opts.RawAccount != "" {
		if err := ValidateStrictIdentifier(opts.RawAccount, "account name"); err != nil {
			return statementReq{}, err
		}
		req.showUnformatted = true
		req.showAllUsers = false
		req.accountName = strings.ToUpper(opts.RawAccount)
	}

	if opts.Account != "" {
		if req.showUnformatted {
			return statementReq{}, fmt.Errorf("the '-b' and '-a' options cannot be combined. Exiting..")
		}
		if err := ValidateStrictIdentifier(opts.Account, "account name"); err != nil {
			return statementReq{}, err
		}
		req.accountName = strings.ToUpper(opts.Account)
	}

	if opts.All {
		if req.showUnformatted {
			return statementReq{}, fmt.Errorf("the '-b' and '-A' options cannot be combined. Exiting..")
		}
		req.showAllAccs = true
	}

	if opts.User != "" {
		if err := ValidateStrictIdentifier(opts.User, "username"); err != nil {
			return statementReq{}, err
		}
		req.thisUser = opts.User
	} else {
		req.thisUser = s.hostInfo().Actor()
		if req.thisUser != "" {
			if err := ValidateStrictIdentifier(req.thisUser, "username"); err != nil {
				return statementReq{}, err
			}
		}
	}

	if opts.UserOnly {
		req.showAllUsers = false
	}
	if !req.showAllUsers && req.showAllAccs {
		return statementReq{}, fmt.Errorf("the '-U' and '-A' options cannot be combined. Exiting..")
	}

	req.useSreport = opts.StartDate != ""
	if opts.EndDate != "" && !req.useSreport {
		return statementReq{}, fmt.Errorf("end date (-e) requires a start date (-s)")
	}
	if req.useSreport {
		if !reYYYYMMDD.MatchString(opts.StartDate) {
			return statementReq{}, fmt.Errorf("invalid start date '%s': expected yyyy-mm-dd", opts.StartDate)
		}
		if req.showUnformatted {
			return statementReq{}, fmt.Errorf("the 'sreport' parameter doesn't make sense for the unformatted balance query. Exiting..")
		}
		req.sreportStart = opts.StartDate
		if opts.EndDate != "" {
			if !reYYYYMMDD.MatchString(opts.EndDate) {
				return statementReq{}, fmt.Errorf("invalid end date '%s': expected yyyy-mm-dd", opts.EndDate)
			}
			req.sreportEnd = opts.EndDate
		} else {
			req.sreportEnd = s.clock().Now().Add(48 * time.Hour).Format("2006-01-02")
		}
	}

	if req.cluster == "" {
		c, err := s.ClusterLocal(ctx)
		if err != nil {
			return statementReq{}, fmt.Errorf("Unable to determine local cluster name via scontrol. Exiting..")
		}
		if err := ValidateStrictIdentifier(c, "cluster name"); err != nil {
			return statementReq{}, err
		}
		req.cluster = c
	}

	return req, nil
}

func (s *Service) loadStatementLimits(ctx context.Context, cluster string, t TRES) (map[string]int64, error) {
	rawLimits, err := s.backend().AccountLimits(ctx, cluster, t.String())
	if err != nil {
		return nil, err
	}
	accLimits := make(map[string]int64, len(rawLimits))
	for acct, limitField := range rawLimits {
		acct = strings.ToUpper(acct)
		if t.IsCPU() {
			if reNumber.MatchString(limitField) {
				accLimits[acct] = roundFloatStr(limitField)
			} else if _, ok := accLimits[acct]; !ok {
				accLimits[acct] = 0
			}
			continue
		}
		m, err := ParseTRESMap(limitField)
		if err != nil {
			return nil, err
		}
		valStr, found := m.Lookup(t)
		if found && valStr != "-1" && reNumber.MatchString(valStr) {
			accLimits[acct] = roundFloatStr(valStr)
		} else if _, ok := accLimits[acct]; !ok {
			accLimits[acct] = 0
		}
	}
	return accLimits, nil
}

func (s *Service) loadStatementUsers(ctx context.Context, req statementReq, acctParam, userParam string, populateMyAccs bool) (map[string]map[string]int64, []string, error) {
	if acctParam != "" {
		if err := ValidateStrictIdentifier(acctParam, "account"); err != nil {
			return nil, nil, err
		}
	}
	if userParam != "" {
		if err := ValidateStrictIdentifier(userParam, "username"); err != nil {
			return nil, nil, err
		}
	}
	rows, err := s.backend().AccountUsers(ctx, req.cluster, acctParam, userParam)
	if err != nil {
		return nil, nil, err
	}
	userUsage := make(map[string]map[string]int64)
	for _, row := range rows {
		acct := strings.ToUpper(row.Account)
		usr := row.User
		if acctParam != "" && acct != strings.ToUpper(acctParam) {
			continue
		}
		if userParam != "" && usr != userParam {
			continue
		}
		if userUsage[acct] == nil {
			userUsage[acct] = make(map[string]int64)
		}
		userUsage[acct][usr] = 0
	}
	var myAccs []string
	if populateMyAccs {
		accts := make([]string, 0, len(userUsage))
		for a := range userUsage {
			accts = append(accts, a)
		}
		sort.Strings(accts)
		for _, a := range accts {
			if req.thisUser != "" {
				if _, ok := userUsage[a][req.thisUser]; ok {
					myAccs = append(myAccs, a)
					continue
				}
			}
			delete(userUsage, a)
		}
	}
	return userUsage, myAccs, nil
}

func (s *Service) loadStatementUsage(
	ctx context.Context,
	req statementReq,
	accounts []string,
	balanceOnly, thisUserOnly bool,
	accLimits map[string]int64,
	userUsage map[string]map[string]int64,
) (accUsage, accRunning map[string]int64, err error) {
	if len(accounts) == 0 {
		if req.useSreport {
			return nil, nil, fmt.Errorf("Unable to run sreport as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
		}
		return nil, nil, fmt.Errorf("Unable to run sshare as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
	}
	acctCSV := strings.Join(accounts, ",")
	if err := ValidateSlurmList(acctCSV, "account list"); err != nil {
		return nil, nil, err
	}
	requested := make(map[string]bool, len(accounts))
	for _, a := range accounts {
		requested[strings.ToUpper(a)] = true
	}

	var rows []slurm.UsageRow
	if req.useSreport {
		rows, err = s.backend().HistoricalUsage(ctx, slurm.HistoryQuery{
			Cluster:   req.cluster,
			Accounts:  accounts,
			StartDate: req.sreportStart,
			EndDate:   req.sreportEnd,
			TRES:      req.tres.String(),
		})
	} else {
		userFilter := ""
		if thisUserOnly {
			if err := ValidateStrictIdentifier(req.thisUser, "username"); err != nil {
				return nil, nil, err
			}
			userFilter = req.thisUser
		}
		rows, err = s.backend().LiveUsage(ctx, slurm.UsageQuery{
			Cluster:       req.cluster,
			Accounts:      accounts,
			User:          userFilter,
			TRES:          req.tres.String(),
			ShowCommitted: req.showCommitted,
		})
	}
	if err != nil {
		return nil, nil, err
	}

	accUsage = make(map[string]int64)
	accRunning = make(map[string]int64)
	for _, row := range rows {
		acct := strings.ToUpper(row.Account)
		if !requested[acct] {
			continue
		}
		if _, active := accLimits[acct]; !active {
			continue
		}
		if row.User == "" {
			accUsage[acct] = row.UsedMins
			if req.showCommitted {
				accRunning[acct] = row.RunMins
			}
			continue
		}
		if balanceOnly {
			continue
		}
		if thisUserOnly {
			if req.thisUser != "" && row.User == req.thisUser {
				if userUsage[acct] == nil {
					userUsage[acct] = make(map[string]int64)
				}
				userUsage[acct][req.thisUser] = row.UsedMins
			}
		} else {
			if userUsage[acct] == nil {
				userUsage[acct] = make(map[string]int64)
			}
			userUsage[acct][row.User] = row.UsedMins
		}
	}
	return accUsage, accRunning, nil
}

func buildBalanceReport(
	req statementReq,
	accLimits, accUsage, accRunning map[string]int64,
	userUsage map[string]map[string]int64,
	multipleUsers, multipleAccs, includeRoot bool,
) *BalanceReport {
	accountList := make([]string, 0, len(userUsage))
	for a := range userUsage {
		accountList = append(accountList, a)
	}
	sort.Strings(accountList)

	if includeRoot {
		for i, a := range accountList {
			if a == "ROOT" {
				copy(accountList[1:i+1], accountList[0:i])
				accountList[0] = "ROOT"
				break
			}
		}
	}

	report := &BalanceReport{
		Cluster:       req.cluster,
		TRES:          req.tres.String(),
		Unit:          "hours",
		Historical:    req.useSreport,
		StartDate:     req.sreportStart,
		EndDate:       req.sreportEnd,
		Accounts:      make([]BalanceAccount, 0, len(accountList)),
		ShowCommitted: req.showCommitted,
		MultipleUsers: multipleUsers,
		MultipleAccs:  multipleAccs,
		CurrentUser:   req.thisUser,
	}

	for _, acct := range accountList {
		accU := accUsage[acct]
		accL := accLimits[acct]
		entry := BalanceAccount{
			Account: acct,
			Usage:   minsToHrs(accU),
			Users:   []BalanceUser{},
		}
		if !req.useSreport {
			lim := minsToHrs(accL)
			entry.Limit = &lim
			if accL != 0 {
				avail := minsToHrs(accL - accU)
				entry.Available = &avail
			}
			if req.showCommitted {
				runH := minsToHrs(accRunning[acct])
				entry.Running = &runH
				if accL != 0 {
					eff := minsToHrs(accL - accU - accRunning[acct])
					entry.EffectiveAvailable = &eff
				}
			}
		}
		if !multipleUsers {
			entry.Users = append(entry.Users, BalanceUser{
				User:    req.thisUser,
				Usage:   minsToHrs(userUsage[acct][req.thisUser]),
				Current: true,
			})
		} else {
			users := make([]string, 0, len(userUsage[acct]))
			for u := range userUsage[acct] {
				users = append(users, u)
			}
			sort.Strings(users)
			for _, u := range users {
				entry.Users = append(entry.Users, BalanceUser{
					User:    u,
					Usage:   minsToHrs(userUsage[acct][u]),
					Current: req.thisUser != "" && u == req.thisUser,
				})
			}
		}
		report.Accounts = append(report.Accounts, entry)
	}
	return report
}

// RawBalance queries the available hours for a single account directly without
// formatting or re-parsing stdout. Available is nil when the limit is 0 (unlimited).
func (s *Service) RawBalance(ctx context.Context, cluster, account, tres string) (RawBalanceResult, error) {
	t, err := ParseTRES(tres)
	if err != nil {
		return RawBalanceResult{}, err
	}
	if err := ValidateStrictIdentifier(account, "account name"); err != nil {
		return RawBalanceResult{}, err
	}
	if cluster != "" {
		if err := ValidateStrictIdentifier(cluster, "cluster name"); err != nil {
			return RawBalanceResult{}, err
		}
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil {
			return RawBalanceResult{}, fmt.Errorf("Unable to determine local cluster name via scontrol. Exiting..")
		}
		if err := ValidateStrictIdentifier(c, "cluster name"); err != nil {
			return RawBalanceResult{}, err
		}
		cluster = c
	}

	accountName := strings.ToUpper(account)
	accLimits, err := s.loadStatementLimits(ctx, cluster, t)
	if err != nil {
		return RawBalanceResult{}, err
	}
	limit, ok := accLimits[accountName]
	if !ok {
		return RawBalanceResult{}, fmt.Errorf("account '%s' doesn't exist. Exiting..", accountName)
	}

	req := statementReq{cluster: cluster, tres: t}
	accUsage, _, err := s.loadStatementUsage(ctx, req, []string{accountName}, true, false, accLimits, nil)
	if err != nil {
		return RawBalanceResult{}, err
	}
	usage, ok := accUsage[accountName]
	if !ok {
		return RawBalanceResult{}, fmt.Errorf("invalid account string '%s'", accountName)
	}

	var availPtr *int64
	if limit != 0 {
		v := minsToHrs(limit - usage)
		availPtr = &v
	}
	return RawBalanceResult{
		Cluster:   cluster,
		Account:   accountName,
		TRES:      t.String(),
		Unit:      "hours",
		Available: availPtr,
	}, nil
}

// BalanceStatement queries and aggregates account/user balance data into a typed BalanceReport.
func (s *Service) BalanceStatement(ctx context.Context, opts StatementOptions) (*BalanceReport, error) {
	req, err := s.normalizeStatementRequest(ctx, opts)
	if err != nil {
		return nil, err
	}

	if req.showUnformatted && req.accountName != "" {
		raw, err := s.RawBalance(ctx, req.cluster, req.accountName, req.tres.String())
		if err != nil {
			return nil, err
		}
		return &BalanceReport{
			Cluster:      raw.Cluster,
			TRES:         raw.TRES,
			Unit:         raw.Unit,
			Raw:          true,
			RawAccount:   raw.Account,
			RawAvailable: raw.Available,
		}, nil
	}

	accLimits, err := s.loadStatementLimits(ctx, req.cluster, req.tres)
	if err != nil {
		return nil, err
	}

	var (
		userUsage     map[string]map[string]int64
		myAccs        []string
		targetAccts   []string
		thisUserOnly  bool
		multipleUsers bool
		multipleAccs  bool
		includeRoot   bool
	)

	switch {
	case req.showAllUsers && req.accountName != "":
		if _, ok := accLimits[req.accountName]; !ok {
			return nil, fmt.Errorf("account '%s' doesn't exist. Exiting..", req.accountName)
		}
		userUsage, _, err = s.loadStatementUsers(ctx, req, req.accountName, "", false)
		if err != nil {
			return nil, err
		}
		targetAccts = []string{req.accountName}
		multipleUsers = true

	case !req.showAllUsers && req.accountName != "":
		if _, ok := accLimits[req.accountName]; !ok {
			return nil, fmt.Errorf("account '%s' doesn't exist. Exiting..", req.accountName)
		}
		userUsage, myAccs, err = s.loadStatementUsers(ctx, req, req.accountName, req.thisUser, true)
		if err != nil {
			return nil, err
		}
		if len(myAccs) == 0 {
			return nil, fmt.Errorf("user '%s' has no association with account '%s'. Exiting..", req.thisUser, req.accountName)
		}
		targetAccts = []string{req.accountName}
		thisUserOnly = true

	case req.showAllUsers && req.showAllAccs:
		userUsage, _, err = s.loadStatementUsers(ctx, req, "", "", false)
		if err != nil {
			return nil, err
		}
		targetAccts = make([]string, 0, len(accLimits))
		for a := range accLimits {
			targetAccts = append(targetAccts, a)
		}
		sort.Strings(targetAccts)
		multipleUsers = true
		multipleAccs = true
		includeRoot = true

	case req.showAllUsers:
		userUsage, myAccs, err = s.loadStatementUsers(ctx, req, "", "", true)
		if err != nil {
			return nil, err
		}
		sort.Strings(myAccs)
		targetAccts = myAccs
		multipleUsers = true
		multipleAccs = true

	default:
		userUsage, myAccs, err = s.loadStatementUsers(ctx, req, "", req.thisUser, true)
		if err != nil {
			return nil, err
		}
		sort.Strings(myAccs)
		targetAccts = myAccs
		thisUserOnly = true
	}

	accUsage, accRunning, err := s.loadStatementUsage(ctx, req, targetAccts, false, thisUserOnly, accLimits, userUsage)
	if err != nil {
		return nil, err
	}
	return buildBalanceReport(req, accLimits, accUsage, accRunning, userUsage, multipleUsers, multipleAccs, includeRoot), nil
}

// BalanceRequest checks whether an account holds enough TRES hours for a request
// by calling RawBalance directly (no stdout buffering or re-parsing).
func (s *Service) BalanceRequest(ctx context.Context, req BalanceCheckRequest) (BalanceCheckResult, error) {
	t, err := ParseTRES(req.TRES)
	if err != nil {
		return BalanceCheckResult{}, err
	}
	if req.RequestedHours <= 0 {
		return BalanceCheckResult{}, fmt.Errorf("time must be greater than 0")
	}

	cluster := req.Cluster
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return BalanceCheckResult{}, err
		}
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return BalanceCheckResult{}, fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
		s.debugf("using local cluster: %s", cluster)
	}

	var warnings []string
	account := req.Account
	if account == "" {
		defAcct, err := s.UserDefaultAccount(ctx, cluster, "")
		if err != nil || defAcct == "" {
			return BalanceCheckResult{}, fmt.Errorf("no account specified, and no default account configured")
		}
		account = defAcct
		warnings = append(warnings, fmt.Sprintf("no account specified, using default: %s", account))
	}

	raw, err := s.RawBalance(ctx, cluster, account, t.String())
	if err != nil {
		return BalanceCheckResult{}, fmt.Errorf("failed to retrieve balance for account '%s' on cluster '%s': %w", account, cluster, err)
	}
	if raw.Available == nil {
		return BalanceCheckResult{}, fmt.Errorf("invalid balance returned for account '%s' on cluster '%s': N/A", account, cluster)
	}

	initial := *raw.Available
	post := initial - req.RequestedHours
	return BalanceCheckResult{
		Cluster:         cluster,
		Account:         account,
		TRES:            t.String(),
		CurrentBalance:  initial,
		RequestedHours:  req.RequestedHours,
		ExpectedBalance: post,
		Sufficient:      post >= 0,
		Warnings:        warnings,
	}, nil
}

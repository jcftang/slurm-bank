package bank

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/user"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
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
	Format        string // -F/--format text|json|csv (default text)
}

// BalanceUserJSON is a user entry in JSON balance output.
type BalanceUserJSON struct {
	User    string `json:"user"`
	Usage   int64  `json:"usage"`
	Current bool   `json:"current"`
}

// BalanceAccountJSON is an account entry in JSON balance output.
type BalanceAccountJSON struct {
	Account            string            `json:"account"`
	Usage              int64             `json:"usage"`
	Limit              *int64            `json:"limit,omitempty"`
	Available          *int64            `json:"available,omitempty"`
	Running            *int64            `json:"running,omitempty"`
	EffectiveAvailable *int64            `json:"effective_available,omitempty"`
	Users              []BalanceUserJSON `json:"users"`
}

// BalanceReportJSON is the top-level JSON output for sbank balance statement.
type BalanceReportJSON struct {
	Cluster    string               `json:"cluster"`
	TRES       string               `json:"tres"`
	Unit       string               `json:"unit"`
	Historical bool                 `json:"historical,omitempty"`
	StartDate  string               `json:"start_date,omitempty"`
	EndDate    string               `json:"end_date,omitempty"`
	Accounts   []BalanceAccountJSON `json:"accounts"`
}

// ValidateOutputFormat validates --format values.
func ValidateOutputFormat(format string) (string, error) {
	if format == "" {
		return "text", nil
	}
	switch format {
	case "text", "json", "csv":
		return format, nil
	default:
		return "", fmt.Errorf("unsupported format '%s'; use 'text', 'json', or 'csv'", format)
	}
}

func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

func envUsername() string {
	if v := os.Getenv("USER"); v != "" {
		return v
	}
	return currentUsername()
}

func minsToHrs(mins int64) int64 {
	if mins == 0 {
		return 0
	}
	return int64(math.Round(float64(mins) / 60.0))
}

func fmtMinsAsHrs(mins int64) string {
	if mins == 0 {
		return "0"
	}
	return FormatThousands(minsToHrs(mins))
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

func tresUnitHeader(tres string) (short, long string) {
	switch {
	case tres == "cpu":
		return "CPU hrs", "CPU Hours"
	case IsGPUTRES(tres):
		if tres == "gres/gpu" {
			return "GPU hrs", "GPU Hours"
		}
		return tres + " hrs", tres + " Hours"
	case tres == "billing":
		return "Billing hrs", "Billing Hours"
	default:
		return tres + " hrs", tres + " Hours"
	}
}

// BalanceStatement prints formatted, raw, JSON, or CSV account/user balance reports.
func (s *Service) BalanceStatement(ctx context.Context, opts StatementOptions, out io.Writer) error {
	tres := opts.TRES
	if tres == "" {
		tres = "cpu"
	}
	if err := ValidateTRES(tres); err != nil {
		return err
	}
	format, err := ValidateOutputFormat(opts.Format)
	if err != nil {
		return err
	}

	showAllUsers := true
	showAllAccs := false
	showUnformatted := false
	accountName := ""

	cluster := opts.Cluster
	if cluster != "" {
		if err := ValidateStrictIdentifier(cluster, "cluster name"); err != nil {
			return err
		}
	}

	if opts.RawAccount != "" {
		if err := ValidateStrictIdentifier(opts.RawAccount, "account name"); err != nil {
			return err
		}
		showUnformatted = true
		showAllUsers = false
		accountName = strings.ToUpper(opts.RawAccount)
	}

	if opts.Account != "" {
		if showUnformatted {
			return fmt.Errorf("the '-b' and '-a' options cannot be combined. Exiting..")
		}
		if err := ValidateStrictIdentifier(opts.Account, "account name"); err != nil {
			return err
		}
		accountName = strings.ToUpper(opts.Account)
	}

	if opts.All {
		if showUnformatted {
			return fmt.Errorf("the '-b' and '-A' options cannot be combined. Exiting..")
		}
		showAllAccs = true
	}

	thisUser := opts.User
	if thisUser != "" {
		if err := ValidateStrictIdentifier(thisUser, "username"); err != nil {
			return err
		}
	} else {
		thisUser = currentUsername()
		if thisUser != "" {
			if err := ValidateStrictIdentifier(thisUser, "username"); err != nil {
				return err
			}
		}
	}

	if opts.UserOnly {
		showAllUsers = false
	}

	if !showAllUsers && showAllAccs {
		return fmt.Errorf("the '-U' and '-A' options cannot be combined. Exiting..")
	}

	useSreport := opts.StartDate != ""
	sreportStart := ""
	sreportEnd := ""
	if opts.EndDate != "" && !useSreport {
		return fmt.Errorf("end date (-e) requires a start date (-s)")
	}
	if useSreport {
		if !reYYYYMMDD.MatchString(opts.StartDate) {
			return fmt.Errorf("invalid start date '%s': expected yyyy-mm-dd", opts.StartDate)
		}
		if showUnformatted {
			return fmt.Errorf("the 'sreport' parameter doesn't make sense for the unformatted balance query. Exiting..")
		}
		sreportStart = opts.StartDate
		if opts.EndDate != "" {
			if !reYYYYMMDD.MatchString(opts.EndDate) {
				return fmt.Errorf("invalid end date '%s': expected yyyy-mm-dd", opts.EndDate)
			}
			sreportEnd = opts.EndDate
		} else {
			sreportEnd = time.Now().Add(48 * time.Hour).Format("2006-01-02")
		}
	}

	if cluster == "" {
		c, err := s.ClusterLocal(ctx)
		if err != nil {
			return fmt.Errorf("Unable to determine local cluster name via scontrol. Exiting..")
		}
		if err := ValidateStrictIdentifier(c, "cluster name"); err != nil {
			return err
		}
		cluster = c
	}

	// Query account limits from sacctmgr
	limitFormat := "format=Account,User,GrpCPUMins"
	if tres != "cpu" {
		limitFormat = "format=Account,User,GrpTRESMins%1000"
	}
	sacctOut, _, err := s.Slurm.RunSacctmgr(ctx,
		"list", "association",
		"cluster="+cluster,
		limitFormat,
		"-p", "-n",
	)
	if err != nil {
		return fmt.Errorf("Unable to run sacctmgr: %w", err)
	}

	accLimits := make(map[string]int64)
	for _, line := range strings.Split(string(sacctOut), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 3 || parts[0] == "" {
			continue
		}
		acct := strings.ToUpper(parts[0])
		usr := parts[1]
		limitField := parts[2]
		if usr != "" {
			continue
		}
		if tres == "cpu" {
			if reNumber.MatchString(limitField) {
				accLimits[acct] = roundFloatStr(limitField)
			} else if _, ok := accLimits[acct]; !ok {
				accLimits[acct] = 0
			}
		} else {
			valStr, found, err := ExtractTRES(limitField, tres)
			if err != nil {
				return err
			}
			if found && valStr != "-1" && reNumber.MatchString(valStr) {
				accLimits[acct] = roundFloatStr(valStr)
			} else if _, ok := accLimits[acct]; !ok {
				accLimits[acct] = 0
			}
		}
	}

	accUsage := make(map[string]int64)
	accRunning := make(map[string]int64)
	userUsage := make(map[string]map[string]int64)
	var myAccs []string

	queryUsersAndAccounts := func(acctParam, userParam string, populateMyAccs bool) error {
		args := []string{
			"list", "accounts", "withassoc", "-np",
			"clusters=" + cluster,
			"format=Account,User",
		}
		if acctParam != "" {
			if err := ValidateStrictIdentifier(acctParam, "account"); err != nil {
				return err
			}
			args = append(args, "accounts="+acctParam)
		}
		if userParam != "" {
			if err := ValidateStrictIdentifier(userParam, "username"); err != nil {
				return err
			}
			args = append(args, "users="+userParam)
		}
		raw, _, err := s.Slurm.RunSacctmgr(ctx, args...)
		if err != nil {
			return fmt.Errorf("Unable to run sacctmgr: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(line, "|")
			if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
				continue
			}
			acct := strings.ToUpper(parts[0])
			usr := parts[1]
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
		if populateMyAccs {
			var accts []string
			for a := range userUsage {
				accts = append(accts, a)
			}
			sort.Strings(accts)
			for _, a := range accts {
				if thisUser != "" {
					if _, ok := userUsage[a][thisUser]; ok {
						myAccs = append(myAccs, a)
						continue
					}
				}
				delete(userUsage, a)
			}
		}
		return nil
	}

	querySreport := func(acctParam string, thisUserOnly bool) error {
		if acctParam == "" {
			return fmt.Errorf("Unable to run sreport as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
		}
		if err := ValidateSlurmList(acctParam, "account list"); err != nil {
			return err
		}
		requested := make(map[string]bool)
		for _, a := range strings.Split(acctParam, ",") {
			requested[strings.ToUpper(a)] = true
		}
		args := []string{"-t", "minutes", "-np"}
		if tres != "cpu" {
			args = append(args, "-T", tres)
		}
		args = append(args,
			"cluster", "AccountUtilizationByUser",
			"start="+sreportStart,
			"end="+sreportEnd,
			"clusters="+cluster,
			"account="+acctParam,
		)
		raw, _, err := s.Slurm.RunSreport(ctx, args...)
		if err != nil {
			return fmt.Errorf("Unable to run sreport: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(line, "|")
			if len(parts) < 5 {
				continue
			}
			acct := strings.ToUpper(parts[1])
			usr := parts[2]
			var rawUsage int64
			if tres != "cpu" && len(parts) >= 6 && strings.EqualFold(parts[4], tres) {
				rawUsage = roundFloatStr(parts[5])
			} else {
				rawUsage = roundFloatStr(parts[4])
			}
			if !requested[acct] {
				continue
			}
			if _, active := accLimits[acct]; !active {
				continue
			}
			if usr == "" {
				accUsage[acct] = rawUsage
			} else if thisUserOnly {
				if thisUser != "" && usr == thisUser {
					if userUsage[acct] == nil {
						userUsage[acct] = make(map[string]int64)
					}
					userUsage[acct][thisUser] = rawUsage
				}
			} else {
				if userUsage[acct] == nil {
					userUsage[acct] = make(map[string]int64)
				}
				userUsage[acct][usr] = rawUsage
			}
		}
		return nil
	}

	querySshare := func(acctParam string, balanceOnly, thisUserOnly bool) error {
		if acctParam == "" {
			return fmt.Errorf("Unable to run sshare as the account list is empty (the user/account doesn't exist on the cluster perhaps)")
		}
		if err := ValidateSlurmList(acctParam, "account list"); err != nil {
			return err
		}
		requested := make(map[string]bool)
		for _, a := range strings.Split(acctParam, ",") {
			requested[strings.ToUpper(a)] = true
		}

		var args []string
		if tres == "cpu" && !opts.ShowCommitted {
			args = []string{"-hp", "-M", cluster}
			if thisUserOnly {
				if err := ValidateStrictIdentifier(thisUser, "username"); err != nil {
					return err
				}
				args = append(args, "-u", thisUser)
			} else {
				args = append(args, "-a")
			}
			args = append(args, "-A", acctParam)
		} else {
			args = []string{"-M", cluster}
			if thisUserOnly {
				if err := ValidateStrictIdentifier(thisUser, "username"); err != nil {
					return err
				}
				args = append(args, "-u", thisUser)
			} else {
				args = append(args, "-a")
			}
			outFields := "Account,User,GrpTRESRaw"
			if tres == "cpu" {
				outFields = "Account,User,RawUsage,TRESRunMins"
			} else if opts.ShowCommitted {
				outFields = "Account,User,GrpTRESRaw,TRESRunMins"
			}
			args = append(args, "-A", acctParam, "-n", "-P", "-o", outFields)
		}

		raw, _, err := s.Slurm.RunSshare(ctx, args...)
		if err != nil {
			return fmt.Errorf("Unable to run sshare: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "CLUSTER:") {
				continue
			}
			parts := strings.Split(line, "|")
			var acct, usr string
			var usageMins, runMins int64
			if tres == "cpu" && !opts.ShowCommitted {
				if len(parts) < 5 || parts[0] == "" {
					continue
				}
				acct = strings.ToUpper(parts[0])
				usr = parts[1]
				if reNumber.MatchString(parts[4]) {
					if f, err := strconv.ParseFloat(parts[4], 64); err == nil {
						usageMins = int64(math.Round(f / 60.0)) // sshare reports seconds
					}
				}
			} else if tres == "cpu" {
				if len(parts) < 4 || parts[0] == "" {
					continue
				}
				acct = strings.ToUpper(parts[0])
				usr = parts[1]
				if reNumber.MatchString(parts[2]) {
					if f, err := strconv.ParseFloat(parts[2], 64); err == nil {
						usageMins = int64(math.Round(f / 60.0))
					}
				}
				valStr, found, err := ExtractTRES(parts[3], "cpu")
				if err != nil {
					return err
				}
				if found {
					runMins = roundFloatStr(valStr)
				}
			} else {
				if len(parts) < 3 || parts[0] == "" {
					continue
				}
				acct = strings.ToUpper(parts[0])
				usr = parts[1]
				valStr, found, err := ExtractTRES(parts[2], tres)
				if err != nil {
					return err
				}
				if found {
					usageMins = roundFloatStr(valStr) // GrpTRESRaw is already in minutes
				}
				if opts.ShowCommitted && len(parts) >= 4 {
					rStr, rFound, err := ExtractTRES(parts[3], tres)
					if err != nil {
						return err
					}
					if rFound {
						runMins = roundFloatStr(rStr)
					}
				}
			}
			if !requested[acct] {
				continue
			}
			if _, active := accLimits[acct]; !active {
				continue
			}
			if usr == "" {
				accUsage[acct] = usageMins
				if opts.ShowCommitted {
					accRunning[acct] = runMins
				}
			} else if !balanceOnly {
				if thisUserOnly {
					if thisUser != "" && usr == thisUser {
						if userUsage[acct] == nil {
							userUsage[acct] = make(map[string]int64)
						}
						userUsage[acct][thisUser] = usageMins
					}
				} else {
					if userUsage[acct] == nil {
						userUsage[acct] = make(map[string]int64)
					}
					userUsage[acct][usr] = usageMins
				}
			}
		}
		return nil
	}

	printResults := func(multipleUsers, multipleAccs, includeRoot bool) error {
		var accountList []string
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

		if format == "json" {
			report := BalanceReportJSON{
				Cluster:    cluster,
				TRES:       tres,
				Unit:       "hours",
				Historical: useSreport,
				StartDate:  sreportStart,
				EndDate:    sreportEnd,
				Accounts:   make([]BalanceAccountJSON, 0, len(accountList)),
			}
			for _, acct := range accountList {
				accU := accUsage[acct]
				accL := accLimits[acct]
				entry := BalanceAccountJSON{
					Account: acct,
					Usage:   minsToHrs(accU),
					Users:   []BalanceUserJSON{},
				}
				if !useSreport {
					lim := minsToHrs(accL)
					entry.Limit = &lim
					if accL != 0 {
						avail := minsToHrs(accL - accU)
						entry.Available = &avail
					}
					if opts.ShowCommitted {
						runH := minsToHrs(accRunning[acct])
						entry.Running = &runH
						if accL != 0 {
							eff := minsToHrs(accL - accU - accRunning[acct])
							entry.EffectiveAvailable = &eff
						}
					}
				}
				if !multipleUsers {
					entry.Users = append(entry.Users, BalanceUserJSON{
						User:    thisUser,
						Usage:   minsToHrs(userUsage[acct][thisUser]),
						Current: true,
					})
				} else {
					var users []string
					for u := range userUsage[acct] {
						users = append(users, u)
					}
					sort.Strings(users)
					for _, u := range users {
						entry.Users = append(entry.Users, BalanceUserJSON{
							User:    u,
							Usage:   minsToHrs(userUsage[acct][u]),
							Current: thisUser != "" && u == thisUser,
						})
					}
				}
				report.Accounts = append(report.Accounts, entry)
			}
			return writeJSON(out, report)
		}

		if format == "csv" {
			var header []string
			if useSreport {
				header = []string{"user", "user_usage", "account", "account_usage"}
			} else if opts.ShowCommitted {
				header = []string{"user", "user_usage", "account", "account_usage", "account_limit", "available", "running", "effective_available"}
			} else {
				header = []string{"user", "user_usage", "account", "account_usage", "account_limit", "available"}
			}
			var csvRows [][]string
			appendCSVRow := func(u string, userU int64, acct string, accU, accL, accR int64) {
				if useSreport {
					csvRows = append(csvRows, []string{
						u,
						strconv.FormatInt(minsToHrs(userU), 10),
						acct,
						strconv.FormatInt(minsToHrs(accU), 10),
					})
				} else {
					avail := "N/A"
					if accL != 0 {
						avail = strconv.FormatInt(minsToHrs(accL-accU), 10)
					}
					row := []string{
						u,
						strconv.FormatInt(minsToHrs(userU), 10),
						acct,
						strconv.FormatInt(minsToHrs(accU), 10),
						strconv.FormatInt(minsToHrs(accL), 10),
						avail,
					}
					if opts.ShowCommitted {
						eff := "N/A"
						if accL != 0 {
							eff = strconv.FormatInt(minsToHrs(accL-accU-accR), 10)
						}
						row = append(row, strconv.FormatInt(minsToHrs(accR), 10), eff)
					}
					csvRows = append(csvRows, row)
				}
			}
			for _, acct := range accountList {
				accU := accUsage[acct]
				accL := accLimits[acct]
				accR := accRunning[acct]
				if !multipleUsers {
					appendCSVRow(thisUser, userUsage[acct][thisUser], acct, accU, accL, accR)
				} else {
					var users []string
					for u := range userUsage[acct] {
						users = append(users, u)
					}
					sort.Strings(users)
					for _, u := range users {
						appendCSVRow(u, userUsage[acct][u], acct, accU, accL, accR)
					}
				}
			}
			return writeCSV(out, header, csvRows)
		}

		// Default text table output (byte-identical to v1.5.0/v2.0 for CPU)
		unitShort, unitLong := tresUnitHeader(tres)
		if useSreport {
			fmt.Fprintf(out, "%s\n", strings.Repeat("-", 70))
			fmt.Fprintf(out, "User/Account Utilisation on %s %s - %s\n", cluster, sreportStart, sreportEnd)
			fmt.Fprintf(out, "Time reported in %s\n", unitLong)
			fmt.Fprintf(out, "%s\n", strings.Repeat("-", 70))
			fmt.Fprintf(out, "%-10s %9s | %14s %9s\n", "User", "Usage", "Account", "Usage")
			fmt.Fprintf(out, "%10s %9s + %14s %9s\n",
				strings.Repeat("-", 10), strings.Repeat("-", 9),
				strings.Repeat("-", 14), strings.Repeat("-", 9))
		} else if opts.ShowCommitted {
			fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s %9s %9s (%s)\n",
				"User", "Usage", "Account", "Usage", "Account Limit", "Available", "Running", "Effective", unitShort)
			fmt.Fprintf(out, "%10s %9s + %14s %9s + %13s %9s %9s %9s\n",
				strings.Repeat("-", 10), strings.Repeat("-", 9),
				strings.Repeat("-", 14), strings.Repeat("-", 9),
				strings.Repeat("-", 13), strings.Repeat("-", 9),
				strings.Repeat("-", 9), strings.Repeat("-", 9))
		} else {
			fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s (%s)\n",
				"User", "Usage", "Account", "Usage", "Account Limit", "Available", unitShort)
			fmt.Fprintf(out, "%10s %9s + %14s %9s + %13s %9s\n",
				strings.Repeat("-", 10), strings.Repeat("-", 9),
				strings.Repeat("-", 14), strings.Repeat("-", 9),
				strings.Repeat("-", 13), strings.Repeat("-", 9))
		}

		printRow := func(userLabel string, userU int64, acct string, accU, accL, accR int64) {
			if useSreport {
				fmt.Fprintf(out, "%-10s %9s | %14s %9s\n",
					userLabel, fmtMinsAsHrs(userU),
					acct, fmtMinsAsHrs(accU))
			} else if opts.ShowCommitted {
				avail := "N/A"
				eff := "N/A"
				if accL != 0 {
					avail = fmtMinsAsHrs(accL - accU)
					eff = fmtMinsAsHrs(accL - accU - accR)
				}
				fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s %9s %9s\n",
					userLabel, fmtMinsAsHrs(userU),
					acct, fmtMinsAsHrs(accU),
					fmtMinsAsHrs(accL), avail, fmtMinsAsHrs(accR), eff)
			} else {
				avail := "N/A"
				if accL != 0 {
					avail = fmtMinsAsHrs(accL - accU)
				}
				fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s\n",
					userLabel, fmtMinsAsHrs(userU),
					acct, fmtMinsAsHrs(accU),
					fmtMinsAsHrs(accL), avail)
			}
		}

		for idx, acct := range accountList {
			if idx > 0 && multipleAccs {
				fmt.Fprintln(out)
			}
			accU := accUsage[acct]
			accL := accLimits[acct]
			accR := accRunning[acct]

			if !multipleUsers {
				printRow(thisUser, userUsage[acct][thisUser], acct, accU, accL, accR)
			} else {
				var users []string
				for u := range userUsage[acct] {
					users = append(users, u)
				}
				sort.Strings(users)
				for _, u := range users {
					label := u
					if thisUser != "" && u == thisUser {
						label = u + " *"
					}
					printRow(label, userUsage[acct][u], acct, accU, accL, accR)
				}
			}
		}
		return nil
	}

	switch {
	case showUnformatted && accountName != "":
		limit, ok := accLimits[accountName]
		if !ok {
			return fmt.Errorf("account '%s' doesn't exist. Exiting..", accountName)
		}
		if err := querySshare(accountName, true, false); err != nil {
			return err
		}
		usage, ok := accUsage[accountName]
		if !ok {
			return fmt.Errorf("invalid account string '%s'", accountName)
		}
		if format == "json" {
			var availPtr *int64
			if limit != 0 {
				v := minsToHrs(limit - usage)
				availPtr = &v
			}
			return writeJSON(out, map[string]any{
				"cluster":   cluster,
				"account":   accountName,
				"tres":      tres,
				"unit":      "hours",
				"available": availPtr,
			})
		}
		if format == "csv" {
			avail := "N/A"
			if limit != 0 {
				avail = strconv.FormatInt(minsToHrs(limit-usage), 10)
			}
			return writeCSV(out, []string{"cluster", "account", "tres", "available"}, [][]string{{cluster, accountName, tres, avail}})
		}
		if limit == 0 {
			fmt.Fprintln(out, "N/A")
		} else {
			fmt.Fprintf(out, "%d\n", minsToHrs(limit-usage))
		}
		return nil

	case showAllUsers && accountName != "":
		if _, ok := accLimits[accountName]; !ok {
			return fmt.Errorf("account '%s' doesn't exist. Exiting..", accountName)
		}
		if err := queryUsersAndAccounts(accountName, "", false); err != nil {
			return err
		}
		if useSreport {
			if err := querySreport(accountName, false); err != nil {
				return err
			}
		} else {
			if err := querySshare(accountName, false, false); err != nil {
				return err
			}
		}
		return printResults(true, false, false)

	case !showAllUsers && accountName != "":
		if _, ok := accLimits[accountName]; !ok {
			return fmt.Errorf("account '%s' doesn't exist. Exiting..", accountName)
		}
		if err := queryUsersAndAccounts(accountName, thisUser, true); err != nil {
			return err
		}
		if len(myAccs) == 0 {
			return fmt.Errorf("user '%s' has no association with account '%s'. Exiting..", thisUser, accountName)
		}
		if useSreport {
			if err := querySreport(accountName, true); err != nil {
				return err
			}
		} else {
			if err := querySshare(accountName, false, true); err != nil {
				return err
			}
		}
		return printResults(false, false, false)

	case showAllUsers && showAllAccs:
		if err := queryUsersAndAccounts("", "", false); err != nil {
			return err
		}
		var allAccts []string
		for a := range accLimits {
			allAccts = append(allAccts, a)
		}
		sort.Strings(allAccts)
		acctCSV := strings.Join(allAccts, ",")
		if useSreport {
			if err := querySreport(acctCSV, false); err != nil {
				return err
			}
		} else {
			if err := querySshare(acctCSV, false, false); err != nil {
				return err
			}
		}
		return printResults(true, true, true)

	case showAllUsers:
		if err := queryUsersAndAccounts("", "", true); err != nil {
			return err
		}
		sort.Strings(myAccs)
		acctCSV := strings.Join(myAccs, ",")
		if useSreport {
			if err := querySreport(acctCSV, false); err != nil {
				return err
			}
		} else {
			if err := querySshare(acctCSV, false, false); err != nil {
				return err
			}
		}
		return printResults(true, true, false)

	default:
		if err := queryUsersAndAccounts("", thisUser, true); err != nil {
			return err
		}
		sort.Strings(myAccs)
		acctCSV := strings.Join(myAccs, ",")
		if useSreport {
			if err := querySreport(acctCSV, true); err != nil {
				return err
			}
		} else {
			if err := querySshare(acctCSV, false, true); err != nil {
				return err
			}
		}
		return printResults(false, false, false)
	}
}

// BalanceRequestWithOptions checks balance for a specific TRES and output format.
func (s *Service) BalanceRequestWithOptions(ctx context.Context, cluster, account string, reqHours int64, tres, format string, verbose bool, out, errOut io.Writer) (bool, error) {
	if tres == "" {
		tres = "cpu"
	}
	if err := ValidateTRES(tres); err != nil {
		return false, err
	}
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return false, err
	}
	if reqHours <= 0 {
		return false, fmt.Errorf("time must be greater than 0")
	}

	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return false, err
		}
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return false, fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
		s.debugf("using local cluster: %s", cluster)
	}

	if account == "" {
		defAcct, err := s.UserDefaultAccount(ctx, cluster, "")
		if err != nil || defAcct == "" {
			return false, fmt.Errorf("no account specified, and no default account configured")
		}
		account = defAcct
		fmt.Fprintf(errOut, "warn: no account specified, using default: %s\n", account)
	}

	var buf bytes.Buffer
	if err := s.BalanceStatement(ctx, StatementOptions{
		Cluster:    cluster,
		RawAccount: account,
		TRES:       tres,
	}, &buf); err != nil {
		return false, fmt.Errorf("failed to retrieve balance for account '%s' on cluster '%s': %w", account, cluster, err)
	}
	raw := strings.TrimSpace(buf.String())
	initial, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return false, fmt.Errorf("invalid balance returned for account '%s' on cluster '%s': %s", account, cluster, raw)
	}

	post := initial - reqHours
	sufficient := post >= 0

	if format == "json" {
		err := writeJSON(out, map[string]any{
			"cluster":          cluster,
			"account":          account,
			"tres":             tres,
			"current_balance":  initial,
			"requested_hours":  reqHours,
			"expected_balance": post,
			"sufficient":       sufficient,
		})
		return sufficient, err
	}
	if format == "csv" {
		err := writeCSV(out,
			[]string{"cluster", "account", "tres", "current_balance", "requested_hours", "expected_balance", "sufficient"},
			[][]string{{
				cluster, account, tres,
				strconv.FormatInt(initial, 10),
				strconv.FormatInt(reqHours, 10),
				strconv.FormatInt(post, 10),
				strconv.FormatBool(sufficient),
			}},
		)
		return sufficient, err
	}

	if verbose {
		fmt.Fprintf(out, "%-20s = %10s\n", "Current balance", FormatThousands(initial))
		fmt.Fprintf(out, "%-20s = %10s\n", "Requested hours", FormatThousands(reqHours))
		if sufficient {
			fmt.Fprintf(out, "%-20s = %10s\n", "Expected balance", FormatThousands(post))
			return true, nil
		}
		fmt.Fprintf(out, "%-20s = %10s  <= warning: job won't run successfully\n", "Expected balance", FormatThousands(post))
		return false, nil
	}

	if sufficient {
		fmt.Fprintf(out, "%d\n", post)
		return true, nil
	}
	fmt.Fprintf(errOut, "warn: The account does not have enough time to complete your request\n")
	fmt.Fprintf(out, "%d\n", post)
	return false, nil
}

// EstimateScriptTRES parses a job script and estimates CPU, GPU, or billing hours.
func (s *Service) EstimateScriptTRES(ctx context.Context, scriptPath, cluster, tres string, errOut io.Writer) (SbatchDirectives, int64, error) {
	if tres == "" {
		tres = "cpu"
	}
	if err := ValidateTRES(tres); err != nil {
		return SbatchDirectives{}, 0, err
	}
	d, err := ParseSbatchFile(scriptPath)
	if err != nil {
		return d, 0, err
	}
	if d.Walltime == "" {
		return d, 0, fmt.Errorf("no time parameter set in the script")
	}

	wallHours, err := ParseSlurmTimeToHours(d.Walltime)
	if err != nil {
		return d, 0, fmt.Errorf("failed to calculate walltime from '%s'", d.Walltime)
	}

	if IsGPUTRES(tres) {
		if d.GPUs <= 0 {
			return d, 0, fmt.Errorf("no GPU directive (--gres=gpu:N, --gpus=N, --gpus-per-node=N, --gpus-per-task=N, or -G N) set in the script")
		}
		totalGPUs, err := effectiveScriptGPUs(d)
		if err != nil {
			return d, 0, err
		}
		gpuHours, err := safeMul(totalGPUs, wallHours)
		if err != nil {
			return d, 0, err
		}
		return d, gpuHours, nil
	}

	if tres == "billing" {
		return s.estimateScriptBilling(ctx, d, cluster, wallHours, errOut)
	}

	if tres != "cpu" {
		return d, 0, fmt.Errorf("script estimation is only supported for 'cpu', 'gres/gpu[:<model>]', or 'billing' (got '%s')", tres)
	}

	cpuHours, err := s.estimateScriptCPU(ctx, d, cluster, wallHours, errOut)
	if err != nil {
		return d, 0, err
	}
	return d, cpuHours, nil
}

func (s *Service) estimateScriptCPU(ctx context.Context, d SbatchDirectives, cluster string, wallHours int64, errOut io.Writer) (int64, error) {
	if d.Tasks == "" && d.Nodes == "" {
		return 0, fmt.Errorf("at least one of tasks (-n) or nodes (-N) must be set in the script")
	}

	var tasks, nodes, cpus int64
	var err error
	if d.Tasks != "" {
		tasks, err = strconv.ParseInt(d.Tasks, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("failed to estimate cpu hours")
		}
	}
	if d.Nodes != "" {
		nodes, err = strconv.ParseInt(d.Nodes, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("failed to estimate cpu hours")
		}
	}
	if d.CPUs != "" {
		cpus, err = strconv.ParseInt(d.CPUs, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("failed to estimate cpu hours")
		}
	}

	if d.Tasks != "" {
		nodes = 0
	}

	cpuHours, warnMsg, err := EstimateCPUHours(nodes, tasks, cpus, wallHours, func() (int64, error) {
		return s.ClusterCPUPerNode(ctx, cluster, false)
	})
	if err != nil {
		return 0, err
	}
	if warnMsg != "" && errOut != nil {
		fmt.Fprintf(errOut, "warn: %s\n", warnMsg)
	}
	return cpuHours, nil
}

// BalanceCheckScript estimates a script's CPU hours and checks the account balance.
func (s *Service) BalanceCheckScript(ctx context.Context, scriptPath, cluster string, verbose bool, out, errOut io.Writer) (bool, error) {
	return s.BalanceCheckScriptWithOptions(ctx, scriptPath, cluster, "cpu", "text", verbose, out, errOut)
}

// BalanceCheckScriptWithOptions estimates a script's CPU or GPU hours and checks balance.
func (s *Service) BalanceCheckScriptWithOptions(ctx context.Context, scriptPath, cluster, tres, format string, verbose bool, out, errOut io.Writer) (bool, error) {
	if scriptPath == "" {
		return false, fmt.Errorf("must specify job script name")
	}
	if cluster == "" {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return false, fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
	}

	d, reqHours, err := s.EstimateScriptTRES(ctx, scriptPath, cluster, tres, errOut)
	if err != nil {
		return false, err
	}

	acc := d.Account
	if acc == "" {
		defAcct, err := s.UserDefaultAccount(ctx, cluster, "")
		if err != nil || defAcct == "" {
			return false, fmt.Errorf("no account specified in the script, and no default account configured")
		}
		acc = defAcct
		fmt.Fprintf(errOut, "warn: no account specified in the script, using default: %s\n", acc)
	}

	return s.BalanceRequestWithOptions(ctx, cluster, acc, reqHours, tres, format, verbose, out, errOut)
}

// effectiveScriptGPUs resolves total GPUs for a script, accounting for per-node
// (--gres=gpu:N, --gpus-per-node=N) and per-task (--gpus-per-task=N) scopes.
func effectiveScriptGPUs(d SbatchDirectives) (int64, error) {
	if d.GPUs <= 0 {
		return 0, nil
	}
	switch d.GPUsScope {
	case "node":
		if d.Nodes != "" {
			nodes, err := strconv.ParseInt(d.Nodes, 10, 64)
			if err != nil || nodes <= 0 {
				return 0, fmt.Errorf("invalid nodes '%s' in script", d.Nodes)
			}
			return safeMul(d.GPUs, nodes)
		}
		return d.GPUs, nil
	case "task":
		if d.Tasks != "" {
			tasks, err := strconv.ParseInt(d.Tasks, 10, 64)
			if err != nil || tasks <= 0 {
				return 0, fmt.Errorf("invalid ntasks '%s' in script", d.Tasks)
			}
			return safeMul(d.GPUs, tasks)
		}
		return d.GPUs, nil
	default:
		return d.GPUs, nil
	}
}

// parseBillingWeights parses a Slurm TRESBillingWeights string (e.g. "CPU=1.0,GRES/gpu=4.0").
func parseBillingWeights(spec string) map[string]float64 {
	weights := make(map[string]float64)
	for _, item := range strings.Split(spec, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(item), "=")
		if !ok {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || f < 0 {
			continue
		}
		weights[strings.ToLower(strings.TrimSpace(k))] = f
	}
	return weights
}

func (s *Service) estimateScriptBilling(ctx context.Context, d SbatchDirectives, cluster string, wallHours int64, errOut io.Writer) (SbatchDirectives, int64, error) {
	rows, err := s.ClusterBillingWeights(ctx, cluster, d.Partition)
	if err != nil {
		return d, 0, err
	}
	var weightSpec string
	for _, r := range rows {
		if d.Partition != "" && strings.EqualFold(r.Partition, d.Partition) {
			weightSpec = r.TRESBillingWeights
			break
		}
		if d.Partition == "" && r.Default {
			weightSpec = r.TRESBillingWeights
			break
		}
	}
	if weightSpec == "" && len(rows) > 0 {
		weightSpec = rows[0].TRESBillingWeights
	}
	if weightSpec == "" {
		return d, 0, fmt.Errorf("no TRESBillingWeights configured on partition/cluster")
	}
	weights := parseBillingWeights(weightSpec)

	var total float64
	if cpuW, ok := weights["cpu"]; ok && cpuW > 0 && (d.Tasks != "" || d.Nodes != "") {
		cpuHrs, err := s.estimateScriptCPU(ctx, d, cluster, wallHours, errOut)
		if err != nil {
			return d, 0, err
		}
		total += cpuW * float64(cpuHrs)
	}
	gpuW := weights["gres/gpu"]
	if gpuW == 0 {
		for k, v := range weights {
			if strings.HasPrefix(k, "gres/gpu:") && v > gpuW {
				gpuW = v
			}
		}
	}
	if gpuW > 0 && d.GPUs > 0 {
		totalGPUs, err := effectiveScriptGPUs(d)
		if err != nil {
			return d, 0, err
		}
		gpuHrs, err := safeMul(totalGPUs, wallHours)
		if err != nil {
			return d, 0, err
		}
		total += gpuW * float64(gpuHrs)
	}
	if total <= 0 {
		return d, 0, fmt.Errorf("unable to estimate billing hours from script directives and weights '%s'", weightSpec)
	}
	est := int64(math.Ceil(total))
	if est <= 0 {
		est = 1
	}
	return d, est, nil
}

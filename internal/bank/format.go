package bank

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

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

// FormatThousands formats an integer with comma thousands separators.
func FormatThousands(n int64) string {
	neg := n < 0
	var u uint64
	if neg {
		u = uint64(-(n + 1)) + 1
	} else {
		u = uint64(n)
	}
	s := strconv.FormatUint(u, 10)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(s[:rem])
	for i := rem; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCSV(out io.Writer, header []string, rows [][]string) error {
	w := csv.NewWriter(out)
	if len(header) > 0 {
		_ = w.Write(header)
	}
	for _, row := range rows {
		_ = w.Write(row)
	}
	w.Flush()
	return w.Error()
}

// FormatBalanceReport renders a BalanceReport (including raw -b reports) in
// text, json, or csv format.
func FormatBalanceReport(report *BalanceReport, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	if report.Raw {
		return formatRawBalance(RawBalanceResult{
			Cluster:   report.Cluster,
			Account:   report.RawAccount,
			TRES:      report.TRES,
			Unit:      report.Unit,
			Available: report.RawAvailable,
		}, format, out)
	}

	switch format {
	case "json":
		return writeJSON(out, report)
	case "csv":
		var header []string
		if report.Historical {
			header = []string{"user", "user_usage", "account", "account_usage"}
		} else if report.ShowCommitted {
			header = []string{"user", "user_usage", "account", "account_usage", "account_limit", "available", "running", "effective_available"}
		} else {
			header = []string{"user", "user_usage", "account", "account_usage", "account_limit", "available"}
		}
		var csvRows [][]string
		for _, acct := range report.Accounts {
			for _, u := range acct.Users {
				if report.Historical {
					csvRows = append(csvRows, []string{
						u.User,
						strconv.FormatInt(u.Usage, 10),
						acct.Account,
						strconv.FormatInt(acct.Usage, 10),
					})
					continue
				}
				limStr := "0"
				if acct.Limit != nil {
					limStr = strconv.FormatInt(*acct.Limit, 10)
				}
				avail := "N/A"
				if acct.Available != nil {
					avail = strconv.FormatInt(*acct.Available, 10)
				}
				row := []string{
					u.User,
					strconv.FormatInt(u.Usage, 10),
					acct.Account,
					strconv.FormatInt(acct.Usage, 10),
					limStr,
					avail,
				}
				if report.ShowCommitted {
					runStr := "0"
					if acct.Running != nil {
						runStr = strconv.FormatInt(*acct.Running, 10)
					}
					eff := "N/A"
					if acct.EffectiveAvailable != nil {
						eff = strconv.FormatInt(*acct.EffectiveAvailable, 10)
					}
					row = append(row, runStr, eff)
				}
				csvRows = append(csvRows, row)
			}
		}
		return writeCSV(out, header, csvRows)
	default:
		unitShort, unitLong := TRES(report.TRES).StatementHeader()
		if report.Historical {
			fmt.Fprintf(out, "%s\n", strings.Repeat("-", 70))
			fmt.Fprintf(out, "User/Account Utilisation on %s %s - %s\n", report.Cluster, report.StartDate, report.EndDate)
			fmt.Fprintf(out, "Time reported in %s\n", unitLong)
			fmt.Fprintf(out, "%s\n", strings.Repeat("-", 70))
			fmt.Fprintf(out, "%-10s %9s | %14s %9s\n", "User", "Usage", "Account", "Usage")
			fmt.Fprintf(out, "%10s %9s + %14s %9s\n",
				strings.Repeat("-", 10), strings.Repeat("-", 9),
				strings.Repeat("-", 14), strings.Repeat("-", 9))
		} else if report.ShowCommitted {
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

		fmtOpt := func(v *int64) string {
			if v == nil {
				return "N/A"
			}
			return FormatThousands(*v)
		}
		fmtHrs := func(v int64) string {
			if v == 0 {
				return "0"
			}
			return FormatThousands(v)
		}

		for idx, acct := range report.Accounts {
			if idx > 0 && report.MultipleAccs {
				fmt.Fprintln(out)
			}
			for _, u := range acct.Users {
				label := u.User
				if report.MultipleUsers && u.Current {
					label = u.User + " *"
				}
				if report.Historical {
					fmt.Fprintf(out, "%-10s %9s | %14s %9s\n",
						label, fmtHrs(u.Usage),
						acct.Account, fmtHrs(acct.Usage))
				} else if report.ShowCommitted {
					lim := int64(0)
					if acct.Limit != nil {
						lim = *acct.Limit
					}
					run := int64(0)
					if acct.Running != nil {
						run = *acct.Running
					}
					fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s %9s %9s\n",
						label, fmtHrs(u.Usage),
						acct.Account, fmtHrs(acct.Usage),
						fmtHrs(lim), fmtOpt(acct.Available), fmtHrs(run), fmtOpt(acct.EffectiveAvailable))
				} else {
					lim := int64(0)
					if acct.Limit != nil {
						lim = *acct.Limit
					}
					fmt.Fprintf(out, "%-10s %9s | %14s %9s | %13s %9s\n",
						label, fmtHrs(u.Usage),
						acct.Account, fmtHrs(acct.Usage),
						fmtHrs(lim), fmtOpt(acct.Available))
				}
			}
		}
		return nil
	}
}

func formatRawBalance(raw RawBalanceResult, format string, out io.Writer) error {
	switch format {
	case "json":
		return writeJSON(out, map[string]any{
			"cluster":   raw.Cluster,
			"account":   raw.Account,
			"tres":      raw.TRES,
			"unit":      raw.Unit,
			"available": raw.Available,
		})
	case "csv":
		avail := "N/A"
		if raw.Available != nil {
			avail = strconv.FormatInt(*raw.Available, 10)
		}
		return writeCSV(out, []string{"cluster", "account", "tres", "available"}, [][]string{{raw.Cluster, raw.Account, raw.TRES, avail}})
	default:
		if raw.Available == nil {
			fmt.Fprintln(out, "N/A")
		} else {
			fmt.Fprintf(out, "%d\n", *raw.Available)
		}
		return nil
	}
}

// FormatBalanceCheck renders a BalanceCheckResult in text, json, or csv format.
func FormatBalanceCheck(res BalanceCheckResult, format string, verbose bool, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, res)
	case "csv":
		return writeCSV(out,
			[]string{"cluster", "account", "tres", "current_balance", "requested_hours", "expected_balance", "sufficient"},
			[][]string{{
				res.Cluster, res.Account, res.TRES,
				strconv.FormatInt(res.CurrentBalance, 10),
				strconv.FormatInt(res.RequestedHours, 10),
				strconv.FormatInt(res.ExpectedBalance, 10),
				strconv.FormatBool(res.Sufficient),
			}},
		)
	default:
		if verbose {
			fmt.Fprintf(out, "%-20s = %10s\n", "Current balance", FormatThousands(res.CurrentBalance))
			fmt.Fprintf(out, "%-20s = %10s\n", "Requested hours", FormatThousands(res.RequestedHours))
			if res.Sufficient {
				fmt.Fprintf(out, "%-20s = %10s\n", "Expected balance", FormatThousands(res.ExpectedBalance))
				return nil
			}
			fmt.Fprintf(out, "%-20s = %10s  <= warning: job won't run successfully\n", "Expected balance", FormatThousands(res.ExpectedBalance))
			return nil
		}
		fmt.Fprintf(out, "%d\n", res.ExpectedBalance)
		return nil
	}
}

// FormatClusterList renders cluster names in text, json, or csv.
func FormatClusterList(clusters []string, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, clusters)
	case "csv":
		rows := make([][]string, 0, len(clusters))
		for _, c := range clusters {
			rows = append(rows, []string{c})
		}
		return writeCSV(out, []string{"cluster"}, rows)
	default:
		for _, c := range clusters {
			fmt.Fprintln(out, c)
		}
		return nil
	}
}

// FormatClusterCapacity renders capacity rows in text, json, or csv.
func FormatClusterCapacity(rows []ClusterCapacityRow, displayPeriod, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, rows)
	case "csv":
		csvRows := make([][]string, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []string{
				r.Cluster,
				strconv.FormatInt(r.Cores, 10),
				r.Period,
				strconv.FormatInt(r.Hours, 10),
				strconv.FormatInt(r.Minutes, 10),
				strconv.FormatInt(r.Seconds, 10),
			})
		}
		return writeCSV(out, []string{"cluster", "cores", "period", "hours", "minutes", "seconds"}, csvRows)
	default:
		if displayPeriod == "" {
			displayPeriod = "all"
		}
		switch displayPeriod {
		case "hours", "minutes", "seconds", "all":
		default:
			return fmt.Errorf("invalid display period: %s", displayPeriod)
		}
		for _, r := range rows {
			var result string
			switch displayPeriod {
			case "hours":
				result = fmt.Sprintf("%16s", FormatThousands(r.Hours)+" hrs")
			case "minutes":
				result = fmt.Sprintf("%20s", FormatThousands(r.Minutes)+" mins")
			case "seconds":
				result = fmt.Sprintf("%22s", FormatThousands(r.Seconds)+" secs")
			case "all":
				result = fmt.Sprintf("%16s", FormatThousands(r.Hours)+" hrs") +
					fmt.Sprintf("%20s", FormatThousands(r.Minutes)+" mins") +
					fmt.Sprintf("%22s", FormatThousands(r.Seconds)+" secs")
			}
			fmt.Fprintf(out, "Cluster = %-10s", r.Cluster)
			if r.Partition != "" {
				fmt.Fprintf(out, "Partition = %-9s", r.Partition)
			}
			fmt.Fprintf(out, "Cores = %6d  ", r.Cores)
			fmt.Fprintf(out, "Period = %-7s", r.Period)
			fmt.Fprintf(out, "Avail = %s\n", result)
		}
		return nil
	}
}

// FormatBillingWeights renders partition billing weights in text, json, or csv.
func FormatBillingWeights(rows []PartitionBillingWeight, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, rows)
	case "csv":
		csvRows := make([][]string, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []string{r.Cluster, r.Partition, strconv.FormatBool(r.Default), r.TRESBillingWeights})
		}
		return writeCSV(out, []string{"cluster", "partition", "default", "tres_billing_weights"}, csvRows)
	default:
		fmt.Fprintf(out, "%-14s %-16s %-8s %s\n", "Cluster", "Partition", "Default", "TRESBillingWeights")
		fmt.Fprintf(out, "%s\n", strings.Repeat("-", 72))
		for _, r := range rows {
			w := r.TRESBillingWeights
			if w == "" {
				w = "(none)"
			}
			def := "no"
			if r.Default {
				def = "yes"
			}
			fmt.Fprintf(out, "%-14s %-16s %-8s %s\n", r.Cluster, r.Partition, def, w)
		}
		return nil
	}
}

// FormatCoordinators renders account coordinators in text, json, or csv.
func FormatCoordinators(rows []CoordinatorRow, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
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

// FormatProjects renders project rows in text, json, or csv.
func FormatProjects(rows []ProjectRow, rawText, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, rows)
	case "csv":
		csvRows := make([][]string, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []string{r.Cluster, r.Account})
		}
		return writeCSV(out, []string{"cluster", "account"}, csvRows)
	default:
		_, err := io.WriteString(out, rawText)
		return err
	}
}

// FormatUsers renders user rows in text, json, or csv.
func FormatUsers(rows []UserRow, rawText, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, rows)
	case "csv":
		csvRows := make([][]string, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []string{r.User, r.DefaultAccount, r.AdminLevel})
		}
		return writeCSV(out, []string{"user", "default_account", "admin_level"}, csvRows)
	default:
		_, err := io.WriteString(out, rawText)
		return err
	}
}

// FormatUserAccount renders a user's default account result in text, json, or csv.
func FormatUserAccount(res UserAccountResult, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, map[string]string{
			"user":            res.User,
			"cluster":         res.Cluster,
			"default_account": res.DefaultAccount,
		})
	case "csv":
		return writeCSV(out, []string{"user", "cluster", "default_account"}, [][]string{{res.User, res.Cluster, res.DefaultAccount}})
	default:
		if res.RawText != "" {
			_, err := io.WriteString(out, res.RawText)
			return err
		}
		if res.DefaultAccount != "" {
			fmt.Fprintln(out, res.DefaultAccount)
		}
		return nil
	}
}

// FormatAudit writes audit entries in text, json, or csv format.
func FormatAudit(entries []AuditEntry, format string, out io.Writer) error {
	format, err := ValidateOutputFormat(format)
	if err != nil {
		return err
	}
	switch format {
	case "json":
		return writeJSON(out, entries)
	case "csv":
		rows := make([][]string, 0, len(entries))
		for _, e := range entries {
			jobStr := ""
			if e.JobID > 0 {
				jobStr = strconv.FormatInt(e.JobID, 10)
			}
			rows = append(rows, []string{
				e.Timestamp, e.Op, e.Actor, e.Host, e.Cluster, e.Account, e.TRES,
				strconv.FormatInt(e.DeltaHours, 10),
				strconv.FormatInt(e.BeforeMins, 10),
				strconv.FormatInt(e.AfterMins, 10),
				jobStr, e.Reason, strconv.FormatBool(e.Forced),
			})
		}
		return writeCSV(out, []string{
			"ts", "op", "actor", "host", "cluster", "account", "tres",
			"delta_hours", "before_mins", "after_mins", "job_id", "reason", "forced",
		}, rows)
	default:
		fmt.Fprintf(out, "%-20s %-12s %-10s %-12s %-14s %-12s %8s %10s %10s  %s\n",
			"Timestamp", "Op", "Actor", "Cluster", "Account", "TRES", "DeltaHr", "BeforeMin", "AfterMin", "Reason")
		fmt.Fprintf(out, "%s\n", strings.Repeat("-", 120))
		for _, e := range entries {
			reason := e.Reason
			if e.JobID > 0 {
				if reason != "" {
					reason = fmt.Sprintf("job=%d %s", e.JobID, reason)
				} else {
					reason = fmt.Sprintf("job=%d", e.JobID)
				}
			}
			fmt.Fprintf(out, "%-20s %-12s %-10s %-12s %-14s %-12s %8d %10d %10d  %s\n",
				e.Timestamp, e.Op, e.Actor, e.Cluster, e.Account, e.TRES,
				e.DeltaHours, e.BeforeMins, e.AfterMins, reason)
		}
		return nil
	}
}

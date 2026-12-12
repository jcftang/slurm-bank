package bank

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	reSinfoCluster = regexp.MustCompile(`^CLUSTER:\s*(\S+)`)
	reSinfoCPUs    = regexp.MustCompile(`^\d+/\d+/\d+/(\d+)`)
)

// ClusterLocal returns the local cluster name from scontrol show config.
func (s *Service) ClusterLocal(ctx context.Context) (string, error) {
	out, _, err := s.Slurm.RunScontrol(ctx, "show", "config")
	if err != nil {
		return "", fmt.Errorf("Unable to run scontrol: %w", err)
	}
	var name string
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "ClusterName") {
			fields := strings.Fields(v)
			if len(fields) > 0 {
				name = fields[0]
			}
		}
	}
	if name == "" {
		return "", fmt.Errorf("unable to determine local cluster")
	}
	return name, nil
}

// ClusterListAll returns all cluster names registered in slurmdbd.
func (s *Service) ClusterListAll(ctx context.Context) ([]string, error) {
	out, _, err := s.Slurm.RunSacctmgr(ctx, "-n", "list", "cluster", "format=cluster%30")
	if err != nil {
		return nil, err
	}
	var clusters []string
	for _, line := range strings.Split(string(out), "\n") {
		c := strings.TrimSpace(line)
		if c != "" {
			clusters = append(clusters, c)
		}
	}
	return clusters, nil
}

// ClusterCreate registers a cluster in slurmdbd.
func (s *Service) ClusterCreate(ctx context.Context, cluster string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	_, _, err := s.Slurm.RunSacctmgr(ctx, "-i", "create", "cluster", cluster)
	return err
}

// ClusterDelete deletes a cluster from slurmdbd.
func (s *Service) ClusterDelete(ctx context.Context, cluster string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	_, _, err := s.Slurm.RunSacctmgr(ctx, "-i", "delete", "cluster", cluster)
	return err
}

// ClusterCPUPerNode returns the max (or min) CPUs per node from sinfo.
func (s *Service) ClusterCPUPerNode(ctx context.Context, cluster string, min bool) (int64, error) {
	args := []string{"-h", "--format", "%c %P"}
	if cluster != "" && cluster != "null" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return 0, err
		}
		args = append(args, "-M"+cluster)
	}
	out, _, err := s.Slurm.RunSinfo(ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to query sinfo for CPUs per node")
	}

	found := false
	var best int64
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		raw := strings.TrimSuffix(fields[0], "+")
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			continue
		}
		if !found || (min && n < best) || (!min && n > best) {
			best = n
			found = true
		}
	}
	if !found {
		return 0, fmt.Errorf("unable to determine integer CPUs per node from sinfo output: ")
	}
	return best, nil
}

var intervalSecs = map[string]int64{
	"year":  60 * 60 * 24 * 365,
	"month": 60 * 60 * 24 * 30,
	"week":  60 * 60 * 24 * 7,
	"day":   60 * 60 * 24,
}

// ClusterCapacityRow represents a single capacity record for JSON/CSV output.
type ClusterCapacityRow struct {
	Cluster   string `json:"cluster"`
	Partition string `json:"partition,omitempty"`
	Cores     int64  `json:"cores"`
	Period    string `json:"period"`
	Hours     int64  `json:"hours"`
	Minutes   int64  `json:"minutes"`
	Seconds   int64  `json:"seconds"`
}

// ClusterCPUHrsRows queries sinfo and returns structured capacity rows.
func (s *Service) ClusterCPUHrsRows(ctx context.Context, cluster, partition, interval string) ([]ClusterCapacityRow, error) {
	if interval == "" {
		interval = "year"
	}
	secsPerCore, ok := intervalSecs[interval]
	if !ok {
		return nil, fmt.Errorf("invalid interval: %s", interval)
	}
	if cluster != "" {
		if err := ValidateSlurmList(cluster, "cluster name"); err != nil {
			return nil, err
		}
	}
	if partition != "" {
		if err := ValidateSlurmList(partition, "partition"); err != nil {
			return nil, err
		}
	}

	args := []string{"-o", "%C", "-h"}
	if cluster != "" {
		args = append(args, "-M", cluster)
	}
	if partition != "" {
		args = append(args, "-p", partition)
	}

	raw, _, err := s.Slurm.RunSinfo(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("Unable to run sinfo: %w", err)
	}

	var rows []ClusterCapacityRow
	curCluster := cluster
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if m := reSinfoCluster.FindStringSubmatch(line); m != nil {
			curCluster = m[1]
			continue
		}
		if strings.HasPrefix(line, "CPUS") || strings.TrimSpace(line) == "" {
			continue
		}
		m := reSinfoCPUs.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("Unable to read the number of cores")
		}
		nCores, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || nCores <= 0 {
			return nil, fmt.Errorf("Unable to read the number of cores")
		}
		cpuSecs := nCores * secsPerCore
		label := curCluster
		if label == "" {
			label = "<local>"
		}
		rows = append(rows, ClusterCapacityRow{
			Cluster:   label,
			Partition: partition,
			Cores:     nCores,
			Period:    interval,
			Hours:     cpuSecs / 3600,
			Minutes:   cpuSecs / 60,
			Seconds:   cpuSecs,
		})
	}
	return rows, nil
}

// ClusterCPUHrs formats available CPU hours/minutes/seconds for a cluster and interval.
func (s *Service) ClusterCPUHrs(ctx context.Context, cluster, partition, interval, displayPeriod string, out io.Writer) error {
	if displayPeriod == "" {
		displayPeriod = "all"
	}
	switch displayPeriod {
	case "hours", "minutes", "seconds", "all":
	default:
		return fmt.Errorf("invalid display period: %s", displayPeriod)
	}

	rows, err := s.ClusterCPUHrsRows(ctx, cluster, partition, interval)
	if err != nil {
		return err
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

// FormatClusterCapacity renders capacity rows in json or csv.
func FormatClusterCapacity(rows []ClusterCapacityRow, format string, out io.Writer) error {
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
		return fmt.Errorf("FormatClusterCapacity only supports 'json' or 'csv', got '%s'", format)
	}
}

// PartitionBillingWeight describes TRESBillingWeights for a Slurm partition.
type PartitionBillingWeight struct {
	Cluster            string `json:"cluster"`
	Partition          string `json:"partition"`
	Default            bool   `json:"default"`
	TRESBillingWeights string `json:"tres_billing_weights"`
}

// ClusterBillingWeights inspects TRESBillingWeights across partitions via scontrol.
func (s *Service) ClusterBillingWeights(ctx context.Context, cluster, partition string) ([]PartitionBillingWeight, error) {
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return nil, err
		}
	} else {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return nil, fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
	}
	if partition != "" {
		if err := ValidateIdentifier(partition, "partition"); err != nil {
			return nil, err
		}
	}

	args := []string{"-M", cluster, "-o", "show", "partition"}
	if partition != "" {
		args = append(args, partition)
	}
	raw, _, err := s.Slurm.RunScontrol(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query partition billing weights on %s: %w", cluster, err)
	}

	var rows []PartitionBillingWeight
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CLUSTER:") {
			continue
		}
		var row PartitionBillingWeight
		row.Cluster = cluster
		for _, tok := range strings.Fields(line) {
			k, v, ok := strings.Cut(tok, "=")
			if !ok {
				continue
			}
			switch k {
			case "PartitionName":
				row.Partition = v
			case "Default":
				row.Default = strings.EqualFold(v, "YES")
			case "TRESBillingWeights":
				row.TRESBillingWeights = v
			}
		}
		if row.Partition != "" {
			rows = append(rows, row)
		}
	}
	if rows == nil {
		rows = []PartitionBillingWeight{}
	}
	return rows, nil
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

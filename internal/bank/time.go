package bank

import (
	"fmt"
	"regexp"
	"strconv"
)

var (
	reDHMS = regexp.MustCompile(`^([0-9]+)-([0-9]+):([0-9]+):([0-9]+)$`)
	reDHM  = regexp.MustCompile(`^([0-9]+)-([0-9]+):([0-9]+)$`)
	reDH   = regexp.MustCompile(`^([0-9]+)-([0-9]+)$`)
	reHMS  = regexp.MustCompile(`^([0-9]+):([0-9]+):([0-9]+)$`)
	reMS   = regexp.MustCompile(`^([0-9]+):([0-9]+)$`)
	reM    = regexp.MustCompile(`^([0-9]+)$`)
)

// ParseSlurmTimeToSeconds parses a Slurm time specification into exact seconds
// with int64 overflow protection.
func ParseSlurmTimeToSeconds(s string) (int64, error) {
	var days, hours, mins, secs int64
	var err error

	parse := func(v string) int64 {
		n, e := strconv.ParseInt(v, 10, 64)
		if e != nil && err == nil {
			err = e
		}
		return n
	}

	switch {
	case reDHMS.MatchString(s):
		m := reDHMS.FindStringSubmatch(s)
		days, hours, mins, secs = parse(m[1]), parse(m[2]), parse(m[3]), parse(m[4])
	case reDHM.MatchString(s):
		m := reDHM.FindStringSubmatch(s)
		days, hours, mins = parse(m[1]), parse(m[2]), parse(m[3])
	case reDH.MatchString(s):
		m := reDH.FindStringSubmatch(s)
		days, hours = parse(m[1]), parse(m[2])
	case reHMS.MatchString(s):
		m := reHMS.FindStringSubmatch(s)
		hours, mins, secs = parse(m[1]), parse(m[2]), parse(m[3])
	case reMS.MatchString(s):
		m := reMS.FindStringSubmatch(s)
		mins, secs = parse(m[1]), parse(m[2])
	case reM.MatchString(s):
		mins = parse(s)
	default:
		return 0, fmt.Errorf("invalid time format: %s", s)
	}
	if err != nil {
		return 0, fmt.Errorf("invalid time format: %s", s)
	}

	mulAdd := func(acc, v, factor int64) (int64, bool) {
		if v > (MaxInt-acc)/factor {
			return 0, false
		}
		return acc + v*factor, true
	}
	var totalSecs int64
	var ok bool
	if totalSecs, ok = mulAdd(totalSecs, days, 86400); !ok {
		return 0, fmt.Errorf("time value overflows safe range: %s", s)
	}
	if totalSecs, ok = mulAdd(totalSecs, hours, 3600); !ok {
		return 0, fmt.Errorf("time value overflows safe range: %s", s)
	}
	if totalSecs, ok = mulAdd(totalSecs, mins, 60); !ok {
		return 0, fmt.Errorf("time value overflows safe range: %s", s)
	}
	if totalSecs, ok = mulAdd(totalSecs, secs, 1); !ok {
		return 0, fmt.Errorf("time value overflows safe range: %s", s)
	}
	return totalSecs, nil
}

// ParseSlurmTimeToHours parses a Slurm time specification into rounded whole hours
// (minimum 1 hour), matching sbank time calc behavior without spawning bc.
func ParseSlurmTimeToHours(s string) (int64, error) {
	totalSecs, err := ParseSlurmTimeToSeconds(s)
	if err != nil {
		return 0, err
	}
	if totalSecs > MaxInt-1800 {
		return 0, fmt.Errorf("time value overflows safe range: %s", s)
	}
	wallHours := (totalSecs + 1800) / 3600
	if wallHours == 0 {
		return 1, nil
	}
	return wallHours, nil
}

func safeMul(a, b int64) (int64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	if a > MaxInt/b {
		return 0, fmt.Errorf("estimated CPU hours overflow safe integer range")
	}
	return a * b, nil
}

// EstimateCPUHours computes estimated CPU hours for a job given either nodes or ntasks.
// Returns (cpuHours, optionalWarning, error).
func EstimateCPUHours(nodes, ntasks, cores, hours int64, getCPUsPerNode func() (int64, error)) (int64, string, error) {
	if ntasks < 0 {
		return 0, "", fmt.Errorf("ntasks must be greater than 0")
	}
	if nodes < 0 {
		return 0, "", fmt.Errorf("nodes must be greater than 0")
	}
	if cores < 0 {
		return 0, "", fmt.Errorf("cores must be greater than 0")
	}
	if nodes <= 0 && ntasks <= 0 {
		return 0, "", fmt.Errorf("Please specify either --nodes or --ntasks")
	}
	if nodes > 0 && ntasks > 0 {
		return 0, "", fmt.Errorf("Cannot specify both --nodes and --ntasks")
	}
	if hours <= 0 {
		return 0, "", fmt.Errorf("time must be greater than 0")
	}

	if ntasks > 0 {
		total := ntasks
		if cores > 0 {
			var err error
			total, err = safeMul(total, cores)
			if err != nil {
				return 0, "", err
			}
		}
		res, err := safeMul(total, hours)
		return res, "", err
	}

	var warn string
	if cores <= 0 {
		discovered, err := getCPUsPerNode()
		if err != nil {
			return 0, "", fmt.Errorf("failed to determine cores per node: %w", err)
		}
		cores = discovered
		warn = fmt.Sprintf("no cores-per-node specified - estimating %d", cores)
	}
	total, err := safeMul(nodes, cores)
	if err != nil {
		return 0, "", err
	}
	res, err := safeMul(total, hours)
	return res, warn, err
}

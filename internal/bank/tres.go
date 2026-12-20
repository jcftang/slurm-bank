package bank

import (
	"fmt"
	"strconv"
	"strings"
)

// TRES is a validated Slurm trackable resource name supported by sbank:
// cpu, billing, node, gres/gpu, gres/gpu:<model>, or license/<name>.
type TRES string

// Common TRES constants.
const (
	TRESCPU     TRES = "cpu"
	TRESGPU     TRES = "gres/gpu"
	TRESBilling TRES = "billing"
	TRESNode    TRES = "node"
)

// ParseTRES validates raw and returns a typed TRES.
// An empty string defaults to cpu.
func ParseTRES(raw string) (TRES, error) {
	if raw == "" {
		return TRESCPU, nil
	}
	if err := ValidateTRES(raw); err != nil {
		return "", err
	}
	return TRES(raw), nil
}

// String returns the canonical Slurm TRES name.
func (t TRES) String() string { return string(t) }

// IsCPU reports whether t is cpu.
func (t TRES) IsCPU() bool { return t == TRESCPU }

// IsGPU reports whether t represents generic or model-typed GPUs.
func (t TRES) IsGPU() bool { return IsGPUTRES(string(t)) }

// LimitKey returns the display key used in limit error messages, preserving
// historical "CPU" capitalization while using raw Slurm names for non-CPU TRES
// (e.g. "gres/gpu limit became unset concurrently").
func (t TRES) LimitKey() string {
	if t.IsCPU() {
		return "CPU"
	}
	return string(t)
}

// UnitPrefix returns the prefix used in "<unit>-minutes" / withdrawable errors
// (e.g. "CPU", "GPU", "billing", or raw TRES name).
func (t TRES) UnitPrefix() string {
	switch {
	case t.IsCPU():
		return "CPU"
	case t.IsGPU():
		return "GPU"
	case t == TRESBilling:
		return "billing"
	default:
		return string(t)
	}
}

// HourLabel returns the label used in enforcement precondition errors
// (e.g. "GPU-hour", "billing-hour", "TRES").
func (t TRES) HourLabel() string {
	switch {
	case t.IsGPU():
		return "GPU-hour"
	case t == TRESBilling:
		return "billing-hour"
	default:
		return "TRES"
	}
}

// StatementHeader returns the short and long headers for balance statements.
func (t TRES) StatementHeader() (short, long string) {
	switch {
	case t.IsCPU():
		return "CPU hrs", "CPU Hours"
	case t.IsGPU():
		if t == TRESGPU {
			return "GPU hrs", "GPU Hours"
		}
		return string(t) + " hrs", string(t) + " Hours"
	case t == TRESBilling:
		return "Billing hrs", "Billing Hours"
	default:
		return string(t) + " hrs", string(t) + " Hours"
	}
}

// Limit represents a parsed Slurm TRES/CPU limit value in minutes.
// Set is false when the Slurm field is empty or the "-1" unset sentinel.
type Limit struct {
	Set  bool
	Mins int64
}

// ParseLimitField parses a single Slurm limit field into a Limit.
// It is the single source of truth for the "" / "-1" unset sentinel.
func ParseLimitField(raw, label string) (Limit, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "-1" {
		return Limit{Set: false, Mins: 0}, nil
	}
	v, err := ParseUint(raw, label)
	if err != nil {
		return Limit{}, err
	}
	return Limit{Set: true, Mins: v}, nil
}

// TRESMap represents a parsed comma-separated Slurm TRES key=value list.
// Duplicate keys are rejected at parse time.
type TRESMap map[string]string

// ParseTRESMap parses a comma-separated Slurm TRES list (e.g. "cpu=4,gres/gpu=2"),
// returning an error if any key appears more than once.
func ParseTRESMap(raw string) (TRESMap, error) {
	m := make(TRESMap)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("duplicate %s entries in Slurm TRES data", k)
		}
		m[k] = strings.TrimSpace(v)
	}
	return m, nil
}

// Lookup returns the raw value for t and whether it was present.
func (m TRESMap) Lookup(t TRES) (string, bool) {
	v, ok := m[string(t)]
	return v, ok
}

// Limit parses t's entry as a Limit, treating missing, "", and "-1" as unset.
func (m TRESMap) Limit(t TRES, label string) (Limit, error) {
	raw, ok := m[string(t)]
	if !ok {
		return Limit{Set: false}, nil
	}
	return ParseLimitField(raw, label)
}

// PositiveCount parses t's entry as a strictly positive integer resource count
// (used for AllocTRES refund calculation).
func (m TRESMap) PositiveCount(t TRES, rawSource string) (int64, error) {
	val, ok := m[string(t)]
	if !ok || val == "" {
		return 0, fmt.Errorf("job has no allocated %s in AllocTRES '%s'", t, rawSource)
	}
	n, err := ParseUint(val, "allocated "+string(t))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("job has non-positive allocated %s (%s)", t, val)
	}
	return n, nil
}

// ParseAllocTRES parses an AllocTRES string and extracts a positive count for t.
func ParseAllocTRES(allocTRES string, t TRES) (int64, error) {
	m, err := ParseTRESMap(allocTRES)
	if err != nil {
		return 0, err
	}
	return m.PositiveCount(t, allocTRES)
}

// ParseBillingWeights parses a Slurm TRESBillingWeights spec string
// (e.g. "CPU=1.0,GRES/gpu=4.0") into lowercase TRES keys mapped to non-negative weights.
func ParseBillingWeights(spec string) map[string]float64 {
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

// roundSecsToHours rounds seconds to the nearest whole hour (half-up at 1800s),
// enforcing a minimum of 1 hour and checking for int64 overflow.
func roundSecsToHours(totalSecs int64, overflowMsg string) (int64, error) {
	if totalSecs < 0 {
		return 0, fmt.Errorf("duration must be non-negative")
	}
	if totalSecs > MaxInt-1800 {
		return 0, fmt.Errorf("%s", overflowMsg)
	}
	hours := (totalSecs + 1800) / 3600
	if hours == 0 {
		return 1, nil
	}
	return hours, nil
}

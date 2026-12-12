package bank

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	MaxInt   int64 = math.MaxInt64
	MaxHours int64 = math.MaxInt64 / 60
)

var (
	strictIdentRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*$`)
	slurmListRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*(?:,[A-Za-z0-9_][A-Za-z0-9_.@-]*)*$`)
	tresTypeRe    = regexp.MustCompile(`^(?:cpu|billing|node|gres/gpu(?::[A-Za-z0-9_.-]+)?|license/[A-Za-z0-9_.-]+)$`)
	tresSpecRe    = regexp.MustCompile(`^[A-Za-z0-9_/:.=-]+(?:,[A-Za-z0-9_/:.=-]+)*$`)
)

// ValidateIdentifier validates a single Slurm cluster/account/user identifier
// matching sbank_validate_identifier semantics.
func ValidateIdentifier(value, label string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", label)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s '%s' must not start with '-'", label, value)
	}
	if strings.ContainsRune(value, ',') {
		return fmt.Errorf("%s '%s' must be a single name without commas", label, value)
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			return fmt.Errorf("%s '%s' must not contain whitespace", label, value)
		}
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s '%s' contains unsupported characters", label, value)
		}
	}
	if strings.ContainsAny(value, "=|") {
		return fmt.Errorf("%s '%s' contains unsupported characters", label, value)
	}
	return nil
}

// ValidateStrictIdentifier validates identifiers for balance/cpuhrs queries.
func ValidateStrictIdentifier(value, label string) error {
	if !strictIdentRe.MatchString(value) {
		return fmt.Errorf("invalid %s: '%s'", label, value)
	}
	return nil
}

// ValidateSlurmList validates a comma-separated list of strict Slurm identifiers.
func ValidateSlurmList(value, label string) error {
	if !slurmListRe.MatchString(value) {
		return fmt.Errorf("invalid %s: '%s'", label, value)
	}
	return nil
}

// ParseUint parses a non-negative base-10 integer within [0, MaxInt],
// normalizing leading zeroes from external Slurm output.
func ParseUint(value, label string) (int64, error) {
	if value == "" {
		return 0, fmt.Errorf("unexpected non-numeric %s '%s'", label, value)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, fmt.Errorf("unexpected non-numeric %s '%s'", label, value)
		}
	}
	norm := strings.TrimLeft(value, "0")
	if norm == "" {
		norm = "0"
	}
	v, err := strconv.ParseInt(norm, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s '%s' exceeds the largest value this sbank version can safely calculate", label, norm)
	}
	return v, nil
}

// ParseHours parses a positive whole-hour string without leading zeroes
// and converts it safely to minutes.
func ParseHours(value string) (hours int64, minutes int64, err error) {
	if value == "" {
		return 0, 0, fmt.Errorf("time must be a positive base-10 integer")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, 0, fmt.Errorf("time must be a positive base-10 integer")
		}
	}
	if value == "0" {
		return 0, 0, fmt.Errorf("time must be greater than 0")
	}
	if strings.HasPrefix(value, "0") {
		return 0, 0, fmt.Errorf("time must not contain leading zeroes")
	}
	h, err := strconv.ParseInt(value, 10, 64)
	if err != nil || h > MaxHours {
		return 0, 0, fmt.Errorf("time is too large to convert safely to minutes")
	}
	return h, h * 60, nil
}

// SafeAdd adds two non-negative int64 values, failing on overflow.
func SafeAdd(left, right int64) (int64, error) {
	if left < 0 || right < 0 {
		return 0, fmt.Errorf("accounting operands must be non-negative")
	}
	if left > MaxInt-right {
		return 0, fmt.Errorf("accounting value would overflow sbank's safe integer range")
	}
	return left + right, nil
}

// ValidateTRES checks that tres is a supported banking resource.
// Supported forms: cpu, billing, node, gres/gpu, gres/gpu:<model>, license/<name>.
func ValidateTRES(tres string) error {
	if tresTypeRe.MatchString(tres) {
		return nil
	}
	return fmt.Errorf("unsupported TRES '%s'; use 'cpu', 'gres/gpu', 'gres/gpu:<model>', 'billing', 'node', or 'license/<name>'", tres)
}

// IsGPUTRES reports whether tres represents generic or typed GPUs.
func IsGPUTRES(tres string) bool {
	return tres == "gres/gpu" || strings.HasPrefix(tres, "gres/gpu:")
}

// ValidateTRESSpec validates a Slurm TRES key=value list (e.g. "cpu=4,gres/gpu=2").
func ValidateTRESSpec(spec, label string) error {
	if spec == "" || !tresSpecRe.MatchString(spec) {
		return fmt.Errorf("invalid %s: '%s'", label, spec)
	}
	return nil
}

// ValidateFreeText rejects control characters and newlines in metadata fields like description/org.
func ValidateFreeText(value, label string) error {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains unsupported control characters", label)
		}
	}
	return nil
}

// ValidateLimitInt validates a non-negative integer or -1 (Slurm "clear limit").
func ValidateLimitInt(value, label string) error {
	if value == "-1" {
		return nil
	}
	_, err := ParseUint(value, label)
	return err
}

// ValidateAdminLevel validates a Slurm AdminLevel value.
func ValidateAdminLevel(level string) error {
	switch strings.ToLower(level) {
	case "none", "operator", "admin", "administrator":
		return nil
	default:
		return fmt.Errorf("invalid admin level '%s'; use None, Operator, or Administrator", level)
	}
}

// requireFlag validates a required single Slurm identifier flag.
func requireFlag(val, label string) error {
	if val == "null" {
		return fmt.Errorf("null is not a %s, no %s specified", label, label)
	}
	return ValidateIdentifier(val, label)
}

// requireClusterAndAccount validates required cluster and account flags.
func requireClusterAndAccount(cluster, account string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	return requireFlag(account, "account")
}

// ValidateFairshare validates a Slurm Fairshare value (non-negative integer or "parent").
func ValidateFairshare(value string) error {
	if value == "parent" {
		return nil
	}
	_, err := ParseUint(value, "fairshare")
	return err
}

// ExtractTRES extracts a named TRES value from a comma-separated Slurm TRES string.
func ExtractTRES(list, tres string) (value string, found bool, err error) {
	prefix := tres + "="
	count := 0
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, prefix) {
			count++
			value = part[len(prefix):]
		}
	}
	if count > 1 {
		return "", false, fmt.Errorf("duplicate %s entries in Slurm TRES data", tres)
	}
	if count == 1 {
		return value, true, nil
	}
	return "", false, nil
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

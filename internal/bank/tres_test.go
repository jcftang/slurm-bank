package bank

import (
	"strings"
	"testing"
)

func TestParseTRESAndLabels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw        string
		want       TRES
		isCPU      bool
		isGPU      bool
		limitKey   string
		unitPrefix string
		hourLabel  string
		hdrShort   string
		hdrLong    string
	}{
		{"", TRESCPU, true, false, "CPU", "CPU", "TRES", "CPU hrs", "CPU Hours"},
		{"cpu", TRESCPU, true, false, "CPU", "CPU", "TRES", "CPU hrs", "CPU Hours"},
		{"gres/gpu", TRESGPU, false, true, "gres/gpu", "GPU", "GPU-hour", "GPU hrs", "GPU Hours"},
		{"gres/gpu:a100", TRES("gres/gpu:a100"), false, true, "gres/gpu:a100", "GPU", "GPU-hour", "gres/gpu:a100 hrs", "gres/gpu:a100 Hours"},
		{"billing", TRESBilling, false, false, "billing", "billing", "billing-hour", "Billing hrs", "Billing Hours"},
		{"node", TRESNode, false, false, "node", "node", "TRES", "node hrs", "node Hours"},
		{"license/matlab", TRES("license/matlab"), false, false, "license/matlab", "license/matlab", "TRES", "license/matlab hrs", "license/matlab Hours"},
	}

	for _, tc := range cases {
		got, err := ParseTRES(tc.raw)
		if err != nil {
			t.Fatalf("ParseTRES(%q) unexpected err: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Errorf("ParseTRES(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if got.IsCPU() != tc.isCPU || got.IsGPU() != tc.isGPU {
			t.Errorf("TRES(%q) IsCPU=%v IsGPU=%v, want %v %v", got, got.IsCPU(), got.IsGPU(), tc.isCPU, tc.isGPU)
		}
		if got.LimitKey() != tc.limitKey {
			t.Errorf("TRES(%q).LimitKey() = %q, want %q", got, got.LimitKey(), tc.limitKey)
		}
		if got.UnitPrefix() != tc.unitPrefix {
			t.Errorf("TRES(%q).UnitPrefix() = %q, want %q", got, got.UnitPrefix(), tc.unitPrefix)
		}
		if got.HourLabel() != tc.hourLabel {
			t.Errorf("TRES(%q).HourLabel() = %q, want %q", got, got.HourLabel(), tc.hourLabel)
		}
		hs, hl := got.StatementHeader()
		if hs != tc.hdrShort || hl != tc.hdrLong {
			t.Errorf("TRES(%q).StatementHeader() = (%q,%q), want (%q,%q)", got, hs, hl, tc.hdrShort, tc.hdrLong)
		}
	}

	for _, bad := range []string{"mem", "gres/gpu:", "license/", "cpu,gpu"} {
		if _, err := ParseTRES(bad); err == nil {
			t.Errorf("ParseTRES(%q) expected error", bad)
		}
	}
}

func TestParseLimitField(t *testing.T) {
	t.Parallel()

	for _, unset := range []string{"", "  ", "-1"} {
		lim, err := ParseLimitField(unset, "test limit")
		if err != nil || lim.Set || lim.Mins != 0 {
			t.Errorf("ParseLimitField(%q) = %+v, err=%v; want unset", unset, lim, err)
		}
	}
	lim, err := ParseLimitField("08", "test limit")
	if err != nil || !lim.Set || lim.Mins != 8 {
		t.Errorf("ParseLimitField(08) = %+v, err=%v; want {true 8}", lim, err)
	}
	lim, err = ParseLimitField("0", "test limit")
	if err != nil || !lim.Set || lim.Mins != 0 {
		t.Errorf("ParseLimitField(0) = %+v, err=%v; want {true 0}", lim, err)
	}
	for _, bad := range []string{"-2", "abc", "9223372036854775808"} {
		if _, err := ParseLimitField(bad, "test limit"); err == nil {
			t.Errorf("ParseLimitField(%q) expected error", bad)
		}
	}
}

func TestTRESMapAndAllocTRES(t *testing.T) {
	t.Parallel()

	m, err := ParseTRESMap("billing=20, cpu=8, gres/gpu=-1, gres/gpu:a100=2")
	if err != nil {
		t.Fatalf("ParseTRESMap: %v", err)
	}
	if v, ok := m.Lookup(TRESCPU); !ok || v != "8" {
		t.Errorf("Lookup(cpu) = (%q,%v)", v, ok)
	}
	if lim, err := m.Limit(TRESGPU, "gpu limit"); err != nil || lim.Set {
		t.Errorf("Limit(gres/gpu=-1) = %+v, err=%v; want unset", lim, err)
	}
	if lim, err := m.Limit(TRESNode, "node limit"); err != nil || lim.Set {
		t.Errorf("Limit(missing node) = %+v, err=%v; want unset", lim, err)
	}

	if _, err := ParseTRESMap("gres/gpu=10,gres/gpu=20"); err == nil || !strings.Contains(err.Error(), "duplicate gres/gpu") {
		t.Errorf("expected duplicate error, got %v", err)
	}

	n, err := ParseAllocTRES("billing=20,cpu=8,gres/gpu=2", TRESGPU)
	if err != nil || n != 2 {
		t.Errorf("ParseAllocTRES(gres/gpu) = %d, err=%v; want 2", n, err)
	}
	if _, err := ParseAllocTRES("cpu=8,gres/gpu=0", TRESGPU); err == nil {
		t.Errorf("expected error for zero allocated GPU")
	}
	if _, err := ParseAllocTRES("cpu=8", TRESGPU); err == nil {
		t.Errorf("expected error for missing allocated GPU")
	}
}

func TestParseBillingWeights(t *testing.T) {
	t.Parallel()

	got := ParseBillingWeights("CPU=1.0, GRES/gpu=4.5, bad=abc, neg=-2, node=0")
	if got["cpu"] != 1.0 || got["gres/gpu"] != 4.5 || got["node"] != 0 {
		t.Fatalf("unexpected billing weights: %+v", got)
	}
	if _, ok := got["bad"]; ok {
		t.Errorf("invalid float should be skipped")
	}
	if _, ok := got["neg"]; ok {
		t.Errorf("negative weight should be skipped")
	}
}

func TestRoundSecsToHours(t *testing.T) {
	t.Parallel()

	cases := []struct {
		secs int64
		want int64
	}{
		{0, 1},
		{1, 1},
		{1799, 1},
		{1800, 1},
		{5399, 1},
		{5400, 2},
		{7200, 2},
	}
	for _, tc := range cases {
		got, err := roundSecsToHours(tc.secs, "overflow")
		if err != nil || got != tc.want {
			t.Errorf("roundSecsToHours(%d) = %d, err=%v; want %d", tc.secs, got, err, tc.want)
		}
	}
	if _, err := roundSecsToHours(-1, "overflow"); err == nil {
		t.Errorf("expected error for negative seconds")
	}
	if _, err := roundSecsToHours(MaxInt-1799, "boom overflow"); err == nil || err.Error() != "boom overflow" {
		t.Errorf("expected overflow error, got %v", err)
	}
}

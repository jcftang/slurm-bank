package bank

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
	"unicode"
)

func FuzzParseSlurmTimeToHours(f *testing.F) {
	seeds := []string{
		"4-00:00:00", "2-03:15", "2-03", "03:01:00", "61:00", "60", "1", "0",
		"999999999999999-00:00:00", "9223372036854775807", "", "-1", "abc",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, err := ParseSlurmTimeToHours(s)
		if err == nil && h < 1 {
			t.Fatalf("ParseSlurmTimeToHours(%q) = %d (< 1) with nil error", s, h)
		}
	})
}

func FuzzParseHoursAndUint(f *testing.F) {
	seeds := []string{
		"", "0", "00", "08", "1", "10", "153722867280912930", "153722867280912931",
		"9223372036854775807", "9223372036854775808", "-1", "abc",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if h, m, err := ParseHours(s); err == nil {
			if h <= 0 || h > MaxHours || m != h*60 || m <= 0 {
				t.Fatalf("ParseHours(%q) invalid invariant: h=%d m=%d", s, h, m)
			}
			if strings.HasPrefix(s, "0") {
				t.Fatalf("ParseHours(%q) accepted leading zero", s)
			}
		}
		if u, err := ParseUint(s, "fuzz"); err == nil {
			if u < 0 {
				t.Fatalf("ParseUint(%q) = %d (< 0)", s, u)
			}
		}
	})
}

func FuzzExtractTRES(f *testing.F) {
	f.Add("billing=1,cpu=64,gres/gpu=4", "gres/gpu")
	f.Add("gres/gpu=10,gres/gpu=20", "gres/gpu")
	f.Add("", "gres/gpu")
	f.Add("gres/gpu=-1", "gres/gpu")
	f.Fuzz(func(t *testing.T, list, tres string) {
		_, _, _ = ExtractTRES(list, tres)
	})
}

func FuzzValidateIdentifier(f *testing.F) {
	seeds := []string{
		"", "acct", "-evil", "a,b", "a b", "a=b", "a|b", "a\x00b", "a\nb", "cluster-1_2.3",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if err := ValidateIdentifier(s, "ident"); err == nil {
			if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, ",=|") {
				t.Fatalf("ValidateIdentifier(%q) accepted forbidden syntax", s)
			}
			for _, r := range s {
				if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
					t.Fatalf("ValidateIdentifier(%q) accepted whitespace/control char %U", s, r)
				}
			}
		}
	})
}

func FuzzParseSbatch(f *testing.F) {
	f.Add("#!/bin/bash\n#SBATCH -t 01:00:00 -n 4\necho hi\n")
	f.Add("#SBATCH --exclusive --time=\"02:00:00\" # comment\n")
	f.Add("#SBATCH\t-N2 -c8 -A'acct'\r\n")
	f.Fuzz(func(t *testing.T, script string) {
		_, _ = ParseSbatch(strings.NewReader(script))
	})
}

func FuzzLockFilename(f *testing.F) {
	f.Add("MyCluster", "MyAcct")
	f.Add("../etc/passwd", "../../root")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, cluster, account string) {
		name := LockFilename(cluster, account)
		if !strings.HasPrefix(name, "sbank.") || !strings.HasSuffix(name, ".lock") {
			t.Fatalf("LockFilename(%q, %q) = %q missing prefix/suffix", cluster, account, name)
		}
		if strings.ContainsAny(name, "/\\") {
			t.Fatalf("LockFilename(%q, %q) = %q contains path separator", cluster, account, name)
		}
	})
}

func FuzzParseAllocTRESCount(f *testing.F) {
	f.Add("billing=20,cpu=8,gres/gpu=2", "gres/gpu")
	f.Add("billing=100,cpu=4", "billing")
	f.Add("", "gres/gpu")
	f.Fuzz(func(t *testing.T, allocTRES, tres string) {
		if n, err := ParseAllocTRES(allocTRES, TRES(tres)); err == nil && n <= 0 {
			t.Fatalf("ParseAllocTRES(%q, %q) = %d (<= 0)", allocTRES, tres, n)
		}
	})
}

func FuzzParseSbatchGPUCount(f *testing.F) {
	f.Add("gres", "gpu:a100:4")
	f.Add("gres", "gpu:2,mps:100")
	f.Add("gpus", "h100:8")
	f.Add("gpus", "2")
	f.Fuzz(func(t *testing.T, flag, spec string) {
		if n := ParseSbatchGPUCount(flag, spec); n < 0 {
			t.Fatalf("ParseSbatchGPUCount(%q, %q) = %d (< 0)", flag, spec, n)
		}
	})
}

func FuzzAuditLogScan(f *testing.F) {
	f.Add(`{"ts":"2026-12-10T00:00:00Z","op":"refund","cluster":"c1","job_id":42,"tres":"cpu"}` + "\n")
	f.Add("{corrupted json\n\n")
	f.Fuzz(func(t *testing.T, body string) {
		scanner := bufio.NewScanner(strings.NewReader(body))
		ts, err := scanAuditReaderForRefund(scanner, "c1", 42, "cpu")
		if err != nil && !strings.Contains(err.Error(), "malformed audit log entry at line ") && !strings.Contains(err.Error(), "error scanning audit log") {
			t.Fatalf("unexpected FindRefund error format: %v", err)
		}
		if err == nil && ts != "" {
			return
		}
	})
}

func FuzzFormatters(f *testing.F) {
	f.Add("cluster-1", "acct,with\"quotes")
	f.Add("c\n1", "a\tb")
	f.Fuzz(func(t *testing.T, c, a string) {
		var buf bytes.Buffer
		if err := FormatClusterList([]string{c, a}, "json", &buf); err != nil {
			t.Fatalf("FormatClusterList json err: %v", err)
		}
		var out []string
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("FormatClusterList produced invalid json: %v", err)
		}

		buf.Reset()
		if err := FormatClusterList([]string{c, a}, "csv", &buf); err != nil {
			t.Fatalf("FormatClusterList csv err: %v", err)
		}
		if _, err := csv.NewReader(&buf).ReadAll(); err != nil {
			t.Fatalf("FormatClusterList produced invalid csv: %v", err)
		}
	})
}

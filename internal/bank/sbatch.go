package bank

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// SbatchDirectives holds the resource directives parsed from a job script header.
type SbatchDirectives struct {
	Walltime  string
	Tasks     string
	CPUs      string
	Nodes     string
	Account   string
	Partition string
	GPUs      int64
	GPUsScope string // "total" (--gpus/-G), "node" (--gres=gpu / --gpus-per-node), or "task" (--gpus-per-task)
}

// ParseSbatchFile reads #SBATCH directives from a Slurm batch script file.
func ParseSbatchFile(path string) (SbatchDirectives, error) {
	info, err := os.Stat(path)
	if err != nil {
		return SbatchDirectives{}, fmt.Errorf("no such file: %s", path)
	}
	if info.IsDir() {
		return SbatchDirectives{}, fmt.Errorf("no such file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return SbatchDirectives{}, fmt.Errorf("unable to read: %s", path)
	}
	defer f.Close()
	return ParseSbatch(f)
}

// ParseSbatch parses #SBATCH directives from r, stopping at the first non-blank,
// non-comment line (matching Slurm sbatch header semantics).
func ParseSbatch(r io.Reader) (SbatchDirectives, error) {
	var d SbatchDirectives
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if strings.HasPrefix(line, "#SBATCH") && len(line) > 7 && (line[7] == ' ' || line[7] == '\t') {
			rest := line[7:]
			if idx := strings.IndexByte(rest, '#'); idx >= 0 {
				rest = rest[:idx]
			}
			rest = strings.TrimSpace(rest)
			parseSbatchTokens(rest, &d)
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		break
	}
	if err := scanner.Err(); err != nil {
		return d, err
	}
	return d, nil
}

func stripQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func isKnownLongSbatchFlag(flag string) bool {
	switch flag {
	case "time", "ntasks", "cpus-per-task", "nodes", "account", "partition", "gres", "gpus", "gpus-per-node", "gpus-per-task":
		return true
	}
	return false
}

func isKnownShortSbatchFlag(flag byte) bool {
	switch flag {
	case 't', 'n', 'c', 'N', 'A', 'p', 'G':
		return true
	}
	return false
}

// ParseSbatchGPUCount parses GPU counts from --gres=gpu[:type][:N] or --gpus=[type:]N[,[type:]N...].
func ParseSbatchGPUCount(flag, spec string) int64 {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0
	}
	var total int64
	if flag == "gres" {
		for _, item := range strings.Split(spec, ",") {
			item = strings.TrimSpace(item)
			parts := strings.Split(item, ":")
			if len(parts) == 0 || !strings.EqualFold(parts[0], "gpu") {
				continue
			}
			if len(parts) == 1 {
				// --gres=gpu implies 1 GPU
				total++
				continue
			}
			n, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
			if err == nil && n > 0 {
				total += n
			} else if len(parts) == 2 && parts[1] != "" {
				// --gres=gpu:<type> without count implies 1 GPU
				total++
			}
		}
		return total
	}
	// --gpus / -G / --gpus-per-node / --gpus-per-task: "N" or "type:N" (comma-separated allowed)
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.Split(item, ":")
		n, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
		if err == nil && n > 0 {
			total += n
		}
	}
	return total
}

func parseSbatchTokens(line string, d *SbatchDirectives) {
	fields := strings.Fields(line)
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		if strings.HasPrefix(tok, "--") {
			var flag, arg string
			if eq := strings.IndexByte(tok, '='); eq >= 0 {
				flag = tok[2:eq]
				arg = tok[eq+1:]
			} else {
				flag = tok[2:]
				if !isKnownLongSbatchFlag(flag) || i+1 >= len(fields) {
					continue
				}
				i++
				arg = fields[i]
			}
			arg = stripQuotes(arg)
			switch flag {
			case "time":
				d.Walltime = arg
			case "ntasks":
				d.Tasks = arg
			case "cpus-per-task":
				d.CPUs = arg
			case "nodes":
				d.Nodes = arg
			case "account":
				d.Account = arg
			case "partition":
				d.Partition = arg
			case "gres":
				if g := ParseSbatchGPUCount("gres", arg); g > 0 {
					d.GPUs = g
					d.GPUsScope = "node"
				}
			case "gpus":
				if g := ParseSbatchGPUCount("gpus", arg); g > 0 {
					d.GPUs = g
					d.GPUsScope = "total"
				}
			case "gpus-per-node":
				if g := ParseSbatchGPUCount("gpus", arg); g > 0 {
					d.GPUs = g
					d.GPUsScope = "node"
				}
			case "gpus-per-task":
				if g := ParseSbatchGPUCount("gpus", arg); g > 0 {
					d.GPUs = g
					d.GPUsScope = "task"
				}
			}
		} else if strings.HasPrefix(tok, "-") && len(tok) >= 2 {
			flag := tok[1]
			if !isKnownShortSbatchFlag(flag) {
				continue
			}
			var arg string
			if len(tok) > 2 {
				arg = tok[2:]
			} else if i+1 < len(fields) {
				i++
				arg = fields[i]
			} else {
				continue
			}
			arg = stripQuotes(arg)
			switch flag {
			case 't':
				d.Walltime = arg
			case 'n':
				d.Tasks = arg
			case 'c':
				d.CPUs = arg
			case 'N':
				d.Nodes = arg
			case 'A':
				d.Account = arg
			case 'p':
				d.Partition = arg
			case 'G':
				if g := ParseSbatchGPUCount("gpus", arg); g > 0 {
					d.GPUs = g
					d.GPUsScope = "total"
				}
			}
		}
	}
}

package bank

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// EstimateRequest configures a manual CPU-hour estimate.
type EstimateRequest struct {
	Cluster     string
	Nodes       int64
	Tasks       int64
	CPUsPerTask int64
	Hours       int64
}

// EstimateResult holds a calculated CPU-hour estimate and optional warning.
type EstimateResult struct {
	Hours   int64
	Warning string
}

// ScriptEstimate holds parsed sbatch directives, estimated TRES hours, and any warnings.
type ScriptEstimate struct {
	Directives SbatchDirectives
	Hours      int64
	Warnings   []string
}

// EstimateCPUHours computes estimated CPU hours for a job given either nodes or ntasks.
// When nodes is set without CPUsPerTask, it queries ClusterCPUPerNode internally.
func (s *Service) EstimateCPUHours(ctx context.Context, req EstimateRequest) (EstimateResult, error) {
	return s.estimateCPUHoursWith(req, func() (int64, error) {
		return s.ClusterCPUPerNode(ctx, req.Cluster, false)
	})
}

func (s *Service) estimateCPUHoursWith(req EstimateRequest, discoverCPUs func() (int64, error)) (EstimateResult, error) {
	if req.Tasks < 0 {
		return EstimateResult{}, fmt.Errorf("ntasks must be greater than 0")
	}
	if req.Nodes < 0 {
		return EstimateResult{}, fmt.Errorf("nodes must be greater than 0")
	}
	if req.CPUsPerTask < 0 {
		return EstimateResult{}, fmt.Errorf("cores must be greater than 0")
	}
	if req.Nodes <= 0 && req.Tasks <= 0 {
		return EstimateResult{}, fmt.Errorf("Please specify either --nodes or --ntasks")
	}
	if req.Nodes > 0 && req.Tasks > 0 {
		return EstimateResult{}, fmt.Errorf("Cannot specify both --nodes and --ntasks")
	}
	if req.Hours <= 0 {
		return EstimateResult{}, fmt.Errorf("time must be greater than 0")
	}

	if req.Tasks > 0 {
		total := req.Tasks
		if req.CPUsPerTask > 0 {
			var err error
			total, err = safeMul(total, req.CPUsPerTask)
			if err != nil {
				return EstimateResult{}, err
			}
		}
		res, err := safeMul(total, req.Hours)
		return EstimateResult{Hours: res}, err
	}

	cores := req.CPUsPerTask
	var warn string
	if cores <= 0 {
		discovered, err := discoverCPUs()
		if err != nil {
			return EstimateResult{}, fmt.Errorf("failed to determine cores per node: %w", err)
		}
		cores = discovered
		warn = fmt.Sprintf("no cores-per-node specified - estimating %d", cores)
	}
	total, err := safeMul(req.Nodes, cores)
	if err != nil {
		return EstimateResult{}, err
	}
	res, err := safeMul(total, req.Hours)
	return EstimateResult{Hours: res, Warning: warn}, err
}

// EstimateScript parses a job script and estimates CPU, GPU, or billing hours.
func (s *Service) EstimateScript(ctx context.Context, scriptPath, cluster, tres string) (ScriptEstimate, error) {
	if _, err := ParseTRES(tres); err != nil {
		return ScriptEstimate{}, err
	}
	d, err := ParseSbatchFile(scriptPath)
	if err != nil {
		return ScriptEstimate{Directives: d}, err
	}
	return s.estimateParsedScript(ctx, d, cluster, tres)
}

func (s *Service) estimateParsedScript(ctx context.Context, d SbatchDirectives, cluster, tres string) (ScriptEstimate, error) {
	t, err := ParseTRES(tres)
	if err != nil {
		return ScriptEstimate{Directives: d}, err
	}
	if d.Walltime == "" {
		return ScriptEstimate{Directives: d}, fmt.Errorf("no time parameter set in the script")
	}

	wallHours, err := ParseSlurmTimeToHours(d.Walltime)
	if err != nil {
		return ScriptEstimate{Directives: d}, fmt.Errorf("failed to calculate walltime from '%s'", d.Walltime)
	}

	if t.IsGPU() {
		if d.GPUs <= 0 {
			return ScriptEstimate{Directives: d}, fmt.Errorf("no GPU directive (--gres=gpu:N, --gpus=N, --gpus-per-node=N, --gpus-per-task=N, or -G N) set in the script")
		}
		totalGPUs, err := effectiveScriptGPUs(d)
		if err != nil {
			return ScriptEstimate{Directives: d}, err
		}
		gpuHours, err := safeMul(totalGPUs, wallHours)
		if err != nil {
			return ScriptEstimate{Directives: d}, err
		}
		return ScriptEstimate{Directives: d, Hours: gpuHours}, nil
	}

	if t == TRESBilling {
		return s.estimateScriptBilling(ctx, d, cluster, wallHours)
	}

	if !t.IsCPU() {
		return ScriptEstimate{Directives: d}, fmt.Errorf("script estimation is only supported for 'cpu', 'gres/gpu[:<model>]', or 'billing' (got '%s')", t)
	}

	res, err := s.estimateScriptCPU(ctx, d, cluster, wallHours)
	if err != nil {
		return ScriptEstimate{Directives: d}, err
	}
	var warnings []string
	if res.Warning != "" {
		warnings = append(warnings, res.Warning)
	}
	return ScriptEstimate{Directives: d, Hours: res.Hours, Warnings: warnings}, nil
}

func (s *Service) estimateScriptCPU(ctx context.Context, d SbatchDirectives, cluster string, wallHours int64) (EstimateResult, error) {
	if d.Tasks == "" && d.Nodes == "" {
		return EstimateResult{}, fmt.Errorf("at least one of tasks (-n) or nodes (-N) must be set in the script")
	}

	var tasks, nodes, cpus int64
	var err error
	if d.Tasks != "" {
		tasks, err = strconv.ParseInt(d.Tasks, 10, 64)
		if err != nil {
			return EstimateResult{}, fmt.Errorf("failed to estimate cpu hours")
		}
	}
	if d.Nodes != "" {
		nodes, err = strconv.ParseInt(d.Nodes, 10, 64)
		if err != nil {
			return EstimateResult{}, fmt.Errorf("failed to estimate cpu hours")
		}
	}
	if d.CPUs != "" {
		cpus, err = strconv.ParseInt(d.CPUs, 10, 64)
		if err != nil {
			return EstimateResult{}, fmt.Errorf("failed to estimate cpu hours")
		}
	}

	if d.Tasks != "" {
		nodes = 0
	}

	return s.EstimateCPUHours(ctx, EstimateRequest{
		Cluster:     cluster,
		Nodes:       nodes,
		Tasks:       tasks,
		CPUsPerTask: cpus,
		Hours:       wallHours,
	})
}

// BalanceCheckScript parses a job script, estimates its TRES hours, and checks
// the account balance without writing directly to stdout/stderr.
func (s *Service) BalanceCheckScript(ctx context.Context, scriptPath, cluster, tres string) (BalanceCheckResult, error) {
	if scriptPath == "" {
		return BalanceCheckResult{}, fmt.Errorf("must specify job script name")
	}
	d, err := ParseSbatchFile(scriptPath)
	if err != nil {
		return BalanceCheckResult{}, err
	}
	return s.balanceCheckParsedScript(ctx, d, cluster, tres)
}

func (s *Service) balanceCheckParsedScript(ctx context.Context, d SbatchDirectives, cluster, tres string) (BalanceCheckResult, error) {
	if cluster == "" {
		c, err := s.ClusterLocal(ctx)
		if err != nil || c == "" {
			return BalanceCheckResult{}, fmt.Errorf("no cluster specified, and unable to determine local cluster")
		}
		cluster = c
	}

	est, err := s.estimateParsedScript(ctx, d, cluster, tres)
	if err != nil {
		return BalanceCheckResult{}, err
	}

	acc := d.Account
	var warnings []string
	warnings = append(warnings, est.Warnings...)
	if acc == "" {
		defAcct, err := s.UserDefaultAccount(ctx, cluster, "")
		if err != nil || defAcct == "" {
			return BalanceCheckResult{}, fmt.Errorf("no account specified in the script, and no default account configured")
		}
		acc = defAcct
		warnings = append(warnings, fmt.Sprintf("no account specified in the script, using default: %s", acc))
	}

	res, err := s.BalanceRequest(ctx, BalanceCheckRequest{
		Cluster:        cluster,
		Account:        acc,
		RequestedHours: est.Hours,
		TRES:           tres,
	})
	if err != nil {
		return BalanceCheckResult{}, err
	}
	res.Warnings = append(warnings, res.Warnings...)
	return res, nil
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

func (s *Service) estimateScriptBilling(ctx context.Context, d SbatchDirectives, cluster string, wallHours int64) (ScriptEstimate, error) {
	rows, err := s.ClusterBillingWeights(ctx, cluster, d.Partition)
	if err != nil {
		return ScriptEstimate{Directives: d}, err
	}
	var chosen *PartitionBillingWeight
	for i := range rows {
		if d.Partition != "" && strings.EqualFold(rows[i].Partition, d.Partition) {
			chosen = &rows[i]
			break
		}
		if d.Partition == "" && rows[i].Default {
			chosen = &rows[i]
			break
		}
	}
	if chosen == nil && len(rows) > 0 {
		chosen = &rows[0]
	}
	if chosen == nil || chosen.TRESBillingWeights == "" {
		return ScriptEstimate{Directives: d}, fmt.Errorf("no TRESBillingWeights configured on partition/cluster")
	}

	weights := chosen.Weights
	if len(weights) == 0 {
		weights = ParseBillingWeights(chosen.TRESBillingWeights)
	}

	var total float64
	var warnings []string
	if cpuW, ok := weights["cpu"]; ok && cpuW > 0 && (d.Tasks != "" || d.Nodes != "") {
		cpuRes, err := s.estimateScriptCPU(ctx, d, cluster, wallHours)
		if err != nil {
			return ScriptEstimate{Directives: d}, err
		}
		if cpuRes.Warning != "" {
			warnings = append(warnings, cpuRes.Warning)
		}
		total += cpuW * float64(cpuRes.Hours)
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
			return ScriptEstimate{Directives: d}, err
		}
		gpuHrs, err := safeMul(totalGPUs, wallHours)
		if err != nil {
			return ScriptEstimate{Directives: d}, err
		}
		total += gpuW * float64(gpuHrs)
	}
	if total <= 0 {
		return ScriptEstimate{Directives: d}, fmt.Errorf("unable to estimate billing hours from script directives and weights '%s'", chosen.TRESBillingWeights)
	}
	est := int64(math.Ceil(total))
	if est <= 0 {
		est = 1
	}
	return ScriptEstimate{Directives: d, Hours: est, Warnings: warnings}, nil
}

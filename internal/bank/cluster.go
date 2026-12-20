package bank

import (
	"context"
	"fmt"
)

var intervalSecs = map[string]int64{
	"year":  60 * 60 * 24 * 365,
	"month": 60 * 60 * 24 * 30,
	"week":  60 * 60 * 24 * 7,
	"day":   60 * 60 * 24,
}

// ClusterLocal returns the local cluster name from Slurm configuration.
func (s *Service) ClusterLocal(ctx context.Context) (string, error) {
	return s.backend().LocalCluster(ctx)
}

// ClusterListAll returns all cluster names registered in slurmdbd.
func (s *Service) ClusterListAll(ctx context.Context) ([]string, error) {
	return s.backend().ListClusters(ctx)
}

// ClusterCreate registers a cluster in slurmdbd.
func (s *Service) ClusterCreate(ctx context.Context, cluster string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	return s.backend().CreateCluster(ctx, cluster)
}

// ClusterDelete deletes a cluster from slurmdbd.
func (s *Service) ClusterDelete(ctx context.Context, cluster string) error {
	if err := requireFlag(cluster, "cluster"); err != nil {
		return err
	}
	return s.backend().DeleteCluster(ctx, cluster)
}

// ClusterCPUPerNode returns the max (or min) CPUs per node from Slurm.
func (s *Service) ClusterCPUPerNode(ctx context.Context, cluster string, min bool) (int64, error) {
	if cluster != "" {
		if err := ValidateIdentifier(cluster, "cluster"); err != nil {
			return 0, err
		}
	}
	minCPUs, maxCPUs, err := s.backend().NodeCPURange(ctx, cluster)
	if err != nil {
		return 0, err
	}
	if min {
		return minCPUs, nil
	}
	return maxCPUs, nil
}

// ClusterCapacityRow represents a single capacity record for formatted output.
type ClusterCapacityRow struct {
	Cluster   string `json:"cluster"`
	Partition string `json:"partition,omitempty"`
	Cores     int64  `json:"cores"`
	Period    string `json:"period"`
	Hours     int64  `json:"hours"`
	Minutes   int64  `json:"minutes"`
	Seconds   int64  `json:"seconds"`
}

// ClusterCapacity queries Slurm core counts and returns structured capacity rows.
func (s *Service) ClusterCapacity(ctx context.Context, cluster, partition, interval string) ([]ClusterCapacityRow, error) {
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

	coreRows, err := s.backend().PartitionCores(ctx, cluster, partition)
	if err != nil {
		return nil, err
	}

	rows := make([]ClusterCapacityRow, 0, len(coreRows))
	for _, c := range coreRows {
		cpuSecs := c.Cores * secsPerCore
		label := c.Cluster
		if label == "" {
			label = "<local>"
		}
		rows = append(rows, ClusterCapacityRow{
			Cluster:   label,
			Partition: partition,
			Cores:     c.Cores,
			Period:    interval,
			Hours:     cpuSecs / 3600,
			Minutes:   cpuSecs / 60,
			Seconds:   cpuSecs,
		})
	}
	return rows, nil
}

// PartitionBillingWeight describes TRESBillingWeights for a Slurm partition.
type PartitionBillingWeight struct {
	Cluster            string             `json:"cluster"`
	Partition          string             `json:"partition"`
	Default            bool               `json:"default"`
	TRESBillingWeights string             `json:"tres_billing_weights"`
	Weights            map[string]float64 `json:"-"`
}

// ClusterBillingWeights inspects TRESBillingWeights across partitions.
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

	rawRows, err := s.backend().PartitionBillingWeights(ctx, cluster, partition)
	if err != nil {
		return nil, err
	}

	rows := make([]PartitionBillingWeight, 0, len(rawRows))
	for _, r := range rawRows {
		weights := r.Weights
		if weights == nil && r.Spec != "" {
			weights = ParseBillingWeights(r.Spec)
		}
		rows = append(rows, PartitionBillingWeight{
			Cluster:            r.Cluster,
			Partition:          r.Partition,
			Default:            r.Default,
			TRESBillingWeights: r.Spec,
			Weights:            weights,
		})
	}
	return rows, nil
}

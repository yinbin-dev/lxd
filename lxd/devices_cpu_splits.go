package main

import (
	"slices"
	"strconv"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement"
)

// The cache levels and the reasons of lxd_cpu_split_instances.
const (
	splitLevelL1             = "l1"
	splitLevelL2             = "l2"
	splitLevelL3             = "l3"
	splitReasonSize          = "size"
	splitReasonFragmentation = "fragmentation"
	splitReasonBalance       = "balance"
)

// splitLevels returns the cache levels where cpus do not keep locality in pool, the CPUs of one pool on one NUMA node:
// l1 when cpus take a part of a core, l2 when they take a part of an L2 domain with more than one core, and l3 when
// they use more than one L3 domain.
func splitLevels(cpus []int64, pool []placement.CPUSlot) map[string]bool {
	coreIn := map[int64]bool{}
	coreOut := map[int64]bool{}
	l2In := map[int64]bool{}
	l2Out := map[int64]bool{}
	l2Cores := map[int64]map[int64]bool{}
	l3In := map[int64]bool{}
	for _, slot := range pool {
		if l2Cores[slot.L2Domain] == nil {
			l2Cores[slot.L2Domain] = map[int64]bool{}
		}

		l2Cores[slot.L2Domain][slot.Core] = true
		if slices.Contains(cpus, slot.CPU) {
			coreIn[slot.Core] = true
			l2In[slot.L2Domain] = true
			l3In[slot.L3Domain] = true
		} else {
			coreOut[slot.Core] = true
			l2Out[slot.L2Domain] = true
		}
	}

	levels := map[string]bool{}
	for core := range coreIn {
		if coreOut[core] {
			levels[splitLevelL1] = true
		}
	}

	for l2 := range l2In {
		if l2Out[l2] && len(l2Cores[l2]) > 1 {
			levels[splitLevelL2] = true
		}
	}

	if len(l3In) > 1 {
		levels[splitLevelL3] = true
	}

	return levels
}

// cpuSplits counts the instances whose CPUs do not keep cache locality, by pool, cache level, and reason.
type cpuSplits struct {
	counts   map[[3]string]int
	l2Shared bool // Some L2 domain of the member holds more than one core.
}

// newCPUSplits returns a counter with no instance for the member with the CPUs of rows.
func newCPUSplits(rows []dbCluster.CPURow) *cpuSplits {
	cores := map[int64]map[int64]bool{}
	l2Shared := false
	for _, row := range rows {
		if cores[row.L2Domain] == nil {
			cores[row.L2Domain] = map[int64]bool{}
		}

		cores[row.L2Domain][row.Core] = true
		l2Shared = l2Shared || len(cores[row.L2Domain]) > 1
	}

	return &cpuSplits{
		counts:   map[[3]string]int{},
		l2Shared: l2Shared,
	}
}

// add counts one instance of pool. cpus gives the CPUs of the instance on each NUMA node, and poolCPUs the CPUs of
// pool on each node. The reason of a level is size when PickCPUs on the empty pool of a node also splits the level,
// and otherReason if not. An instance counts at most one time for each level.
func (s *cpuSplits) add(pool string, cpus map[int64][]int64, poolCPUs map[int64][]placement.CPUSlot, otherReason string) {
	reasons := map[string]string{}
	for node, nodeCPUs := range cpus {
		slots := poolCPUs[node]
		levels := splitLevels(nodeCPUs, slots)
		if len(levels) == 0 {
			continue
		}

		empty := make([]placement.CPUSlot, 0, len(slots))
		for _, slot := range slots {
			slot.Load = 0
			empty = append(empty, slot)
		}

		emptyLevels := splitLevels(placement.PickCPUs(empty, len(nodeCPUs), false), slots)
		for level := range levels {
			reason := otherReason
			if emptyLevels[level] {
				reason = splitReasonSize
			}

			if reasons[level] != otherReason {
				reasons[level] = reason
			}
		}
	}

	for level, reason := range reasons {
		s.counts[[3]string{pool, level, reason}]++
	}
}

// poolSlots returns the CPUs of rows in pool on each NUMA node.
func poolSlots(rows []dbCluster.CPURow, pool dbCluster.ResourceType) map[int64][]placement.CPUSlot {
	slots := map[int64][]placement.CPUSlot{}
	for _, row := range rows {
		if row.Pool != pool {
			continue
		}

		slots[row.NUMANode] = append(slots[row.NUMANode], placement.CPUSlot{
			CPU:      row.CPU,
			Core:     row.Core,
			L2Domain: row.L2Domain,
			L3Domain: row.CacheDomain,
		})
	}

	return slots
}

// cpusByNode returns the CPUs of cpus on each NUMA node of rows.
func cpusByNode(cpus []int64, rows []dbCluster.CPURow) map[int64][]int64 {
	byNode := map[int64][]int64{}
	for _, row := range rows {
		if slices.Contains(cpus, row.CPU) {
			byNode[row.NUMANode] = append(byNode[row.NUMANode], row.CPU)
		}
	}

	return byNode
}

// record sets lxd_cpu_split_instances from the counts, with 0 for each series without an instance. It writes the l2
// series only when an L2 domain of the member holds more than one core.
func (s *cpuSplits) record() {
	levels := []string{splitLevelL1, splitLevelL3}
	if s.l2Shared {
		levels = []string{splitLevelL1, splitLevelL2, splitLevelL3}
	}

	reasons := map[string][]string{
		placement.CPUPoolDedicated: {splitReasonSize, splitReasonFragmentation},
		placement.CPUPoolShared:    {splitReasonSize, splitReasonBalance},
	}

	for pool, poolReasons := range reasons {
		for _, level := range levels {
			for _, reason := range poolReasons {
				labels := map[string]string{
					"pool":   pool,
					"level":  level,
					"reason": reason,
				}

				metrics.SetCapabilityGauge(metrics.CPUSplitInstances, labels, float64(s.counts[[3]string{pool, level, reason}]))
			}
		}
	}
}

// recordSharedLoad sets lxd_cpu_shared_load: the highest, the mean, and the lowest load of the shared CPUs of each
// NUMA node, and the cap of the node, in assignments.
func recordSharedLoad(load *sharedLoad) {
	for _, node := range load.nodes() {
		slots := load.nodeSlots(node)
		if len(slots) == 0 {
			continue
		}

		highest := slots[0].Load
		lowest := slots[0].Load
		for _, slot := range slots[1:] {
			highest = max(highest, slot.Load)
			lowest = min(lowest, slot.Load)
		}

		stats := map[string]int64{
			"max":  highest,
			"mean": load.mean(node),
			"min":  lowest,
			"cap":  load.limit(node),
		}

		for stat, value := range stats {
			labels := map[string]string{
				"numa_node": strconv.FormatInt(node, 10),
				"stat":      stat,
			}

			metrics.SetCapabilityGauge(metrics.CPUSharedLoad, labels, float64(value)/assignment)
		}
	}
}

package main

import (
	"maps"
	"slices"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement"
)

// assignment is the load of one pin on one CPU, in thousandths of an assignment.
const assignment = 1000

// sharedLoad is the load of each shared CPU of the member during one pass of the balancer, and the shared capacity
// that the running instances claim on each NUMA node. The unit of load is a thousandth of an assignment.
type sharedLoad struct {
	slots    map[int64]*placement.CPUSlot // The shared CPUs with their cache domains and load, by CPU.
	nodeCPUs map[int64][]int64            // The shared CPUs of each NUMA node, by CPU number.
	claimed  map[int64]int64              // The shared capacity that the running instances claim, by NUMA node.
}

// newSharedLoad returns the shared CPUs with no load: the CPUs of balanceCPUs on each NUMA node of numaNodeToCPU.
// rows gives the core, the L2 domain, and the L3 domain of each CPU. A CPU without a row is its own domain.
func newSharedLoad(balanceCPUs []int64, numaNodeToCPU map[int64][]int64, rows []dbCluster.CPURow) *sharedLoad {
	byCPU := make(map[int64]dbCluster.CPURow, len(rows))
	for _, row := range rows {
		byCPU[row.CPU] = row
	}

	l := &sharedLoad{
		slots:    map[int64]*placement.CPUSlot{},
		nodeCPUs: map[int64][]int64{},
		claimed:  map[int64]int64{},
	}

	for node, ids := range numaNodeToCPU {
		for _, cpu := range intersectCPUs(ids, balanceCPUs) {
			slot := &placement.CPUSlot{
				CPU:      cpu,
				Core:     cpu,
				L2Domain: cpu,
				L3Domain: cpu,
			}

			row, ok := byCPU[cpu]
			if ok {
				slot.Core = row.Core
				slot.L2Domain = row.L2Domain
				slot.L3Domain = row.CacheDomain
			}

			l.slots[cpu] = slot
			l.nodeCPUs[node] = append(l.nodeCPUs[node], cpu)
		}

		slices.Sort(l.nodeCPUs[node])
	}

	return l
}

// claimedSharedCPUs returns the shared capacity of claim on all NUMA nodes.
func claimedSharedCPUs(claim dbCluster.InstanceClaim) int64 {
	var count int64
	for _, shared := range claim.SharedCPUs {
		count += shared.Count
	}

	return count
}

// addClaim adds the shared capacity of claim, the claim of a running instance, to the claimed capacity of each node.
func (l *sharedLoad) addClaim(claim dbCluster.InstanceClaim) {
	for _, shared := range claim.SharedCPUs {
		l.claimed[shared.NUMANode] += shared.Count
	}
}

// addPin adds one assignment to cpu. A CPU outside the shared pool has no load.
func (l *sharedLoad) addPin(cpu int64) {
	slot, ok := l.slots[cpu]
	if ok {
		slot.Load += assignment
	}
}

// addMask adds the load of vcpus threads that can run on each CPU of mask: vcpus/len(mask) assignments on each CPU.
func (l *sharedLoad) addMask(mask []int64, vcpus int) {
	if len(mask) == 0 {
		return
	}

	for _, cpu := range mask {
		slot, ok := l.slots[cpu]
		if ok {
			slot.Load += int64(assignment*vcpus) / int64(len(mask))
		}
	}
}

// mean returns the mean load of the shared CPUs of node: the claimed capacity of node divided by its shared CPUs.
func (l *sharedLoad) mean(node int64) int64 {
	cpus := int64(len(l.nodeCPUs[node]))
	if cpus == 0 {
		return 0
	}

	return l.claimed[node] * assignment / cpus
}

// limit returns the cap of node: the whole number of assignments at or above the mean, plus one.
func (l *sharedLoad) limit(node int64) int64 {
	return ((l.mean(node)+assignment-1)/assignment + 1) * assignment
}

// pick returns count shared CPUs of node with room for one more assignment under the cap, with PickCPUs and the
// lowest load first. It returns fewer CPUs when fewer CPUs have room. When no CPU has room, it picks from all shared
// CPUs of node.
func (l *sharedLoad) pick(node int64, count int) []int64 {
	all := make([]placement.CPUSlot, 0, len(l.nodeCPUs[node]))
	var room []placement.CPUSlot
	for _, cpu := range l.nodeCPUs[node] {
		slot := *l.slots[cpu]
		all = append(all, slot)
		if slot.Load+assignment <= l.limit(node) {
			room = append(room, slot)
		}
	}

	if len(room) == 0 {
		room = all
	}

	return placement.PickCPUs(room, min(count, len(room)), true)
}

// pins returns count pins on picks, and adds the load of each pin: picks, then the CPUs of picks again, the lowest
// load first.
func (l *sharedLoad) pins(picks []int64, count int) []int64 {
	pins := slices.Clone(picks)
	for _, cpu := range picks {
		l.addPin(cpu)
	}

	for len(pins) < count && len(picks) > 0 {
		lowest := picks[0]
		for _, cpu := range picks[1:] {
			if l.slots[cpu] != nil && l.slots[lowest] != nil && l.slots[cpu].Load < l.slots[lowest].Load {
				lowest = cpu
			}
		}

		pins = append(pins, lowest)
		l.addPin(lowest)
	}

	return pins
}

// nodeSlots returns the shared CPUs of node, by CPU number.
func (l *sharedLoad) nodeSlots(node int64) []placement.CPUSlot {
	slots := make([]placement.CPUSlot, 0, len(l.nodeCPUs[node]))
	for _, cpu := range l.nodeCPUs[node] {
		slots = append(slots, *l.slots[cpu])
	}

	return slots
}

// nodes returns the NUMA nodes with shared CPUs, in order.
func (l *sharedLoad) nodes() []int64 {
	return slices.Sorted(maps.Keys(l.nodeCPUs))
}

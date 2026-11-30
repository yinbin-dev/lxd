package models

import (
	"cmp"
	"maps"
	"slices"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// CPUSlot is one CPU that PickCPUs can take, with its domains in the cache hierarchy of its NUMA node.
type CPUSlot struct {
	CPU      int64
	Core     int64 // The L1 domain of the CPU.
	L2Domain int64
	L3Domain int64
	Load     int64 // The load of a shared CPU, in thousandths of an assignment.
}

// cpuLevels is the number of levels of the domain tree of a NUMA node: the L3 domain, the L2 domain, the core, and the
// CPU.
const cpuLevels = 4

// key returns the key of the domain of the slot at level: 0 is the L3 domain, 1 the L2 domain, 2 the core, and 3 the
// CPU.
func (s CPUSlot) key(level int) int64 {
	switch level {
	case 0:
		return s.L3Domain
	case 1:
		return s.L2Domain
	case 2:
		return s.Core
	}

	return s.CPU
}

// cpuDomain is the available CPUs of one domain of the tree.
type cpuDomain struct {
	key   int64
	slots []CPUSlot
}

// pickCandidate is a domain that can hold the remainder of a pick, with the CPUs that the pick takes from it.
type pickCandidate struct {
	domain cpuDomain
	taken  []CPUSlot
	used   []int // The domains at each level below the domain that taken uses, the outer level first.
	order  int64 // The tie-break: the available CPUs (best fit), or the load of taken.
}

// PickCPUs returns count CPUs of slots, the available CPUs of one NUMA node. It finds the smallest domain that holds
// count, then uses as few domains as possible at each lower level, the outer level first. When no domain holds a
// remainder, the domain with the most available CPUs gives all its CPUs. Two domains that are equal on these keys go
// in this order: with leastLoad, the lowest load of the CPUs that the pick takes from the domain, else the fewest
// available CPUs (best fit). Then the lowest key. PickCPUs returns all slots when slots has count CPUs or fewer.
func PickCPUs(slots []CPUSlot, count int, leastLoad bool) []int64 {
	picked := pickSlots(slots, 0, count, leastLoad)
	cpus := make([]int64, 0, len(picked))
	for _, slot := range picked {
		cpus = append(cpus, slot.CPU)
	}

	return cpus
}

// pickSlots returns count slots of one domain whose children are the domains of slots at level.
func pickSlots(slots []CPUSlot, level int, count int, leastLoad bool) []CPUSlot {
	if count <= 0 {
		return nil
	}

	if count >= len(slots) || level >= cpuLevels {
		return slices.Clone(slots[:min(count, len(slots))])
	}

	children := map[int64][]CPUSlot{}
	for _, slot := range slots {
		children[slot.key(level)] = append(children[slot.key(level)], slot)
	}

	kids := make([]cpuDomain, 0, len(children))
	for _, key := range slices.Sorted(maps.Keys(children)) {
		kids = append(kids, cpuDomain{key: key, slots: children[key]})
	}

	var out []CPUSlot
	rest := count
	for {
		var fits []pickCandidate
		for _, kid := range kids {
			if len(kid.slots) >= rest {
				fits = append(fits, newPickCandidate(kid, level, rest, leastLoad))
			}
		}

		if len(fits) > 0 {
			best := slices.MinFunc(fits, comparePickCandidates)
			return append(out, best.taken...)
		}

		// No child holds the remainder. The child with the most available CPUs gives all its CPUs.
		largest := slices.MaxFunc(kids, func(a cpuDomain, b cpuDomain) int {
			return cmp.Or(
				cmp.Compare(len(a.slots), len(b.slots)),
				-cmp.Compare(newPickCandidate(a, level, len(a.slots), leastLoad).order, newPickCandidate(b, level, len(b.slots), leastLoad).order),
				-cmp.Compare(a.key, b.key),
			)
		})

		out = append(out, largest.slots...)
		rest -= len(largest.slots)
		kids = slices.DeleteFunc(kids, func(kid cpuDomain) bool { return kid.key == largest.key })
	}
}

// newPickCandidate returns kid, a child domain at level, with the count CPUs that the pick takes from it.
func newPickCandidate(kid cpuDomain, level int, count int, leastLoad bool) pickCandidate {
	taken := pickSlots(kid.slots, level+1, count, leastLoad)
	candidate := pickCandidate{
		domain: kid,
		taken:  taken,
		order:  int64(len(kid.slots)),
	}

	if leastLoad {
		candidate.order = 0
		for _, slot := range taken {
			candidate.order += slot.Load
		}
	}

	// The CPU level has no domains below it.
	for lower := level + 1; lower < cpuLevels-1; lower++ {
		keys := map[int64]bool{}
		for _, slot := range taken {
			keys[slot.key(lower)] = true
		}

		candidate.used = append(candidate.used, len(keys))
	}

	return candidate
}

// comparePickCandidates orders two candidates: the fewest domains at each lower level, the outer level first, then the
// tie-break of the pool, then the lowest key.
func comparePickCandidates(a pickCandidate, b pickCandidate) int {
	return cmp.Or(
		slices.Compare(a.used, b.used),
		cmp.Compare(a.order, b.order),
		cmp.Compare(a.domain.key, b.domain.key),
	)
}

// dedicatedSlots returns the CPUs of free on node.
func dedicatedSlots(free []dbCluster.FreeCPU, node int64) []CPUSlot {
	var slots []CPUSlot
	for _, cpu := range free {
		if cpu.NUMANode != node {
			continue
		}

		slots = append(slots, CPUSlot{
			CPU:      cpu.CPU,
			Core:     cpu.Core,
			L2Domain: cpu.L2Domain,
			L3Domain: cpu.CacheDomain,
		})
	}

	return slots
}

// pickDedicatedKeeping returns count free dedicated CPUs of node from free. It keeps the free CPUs of held first, with
// PickCPUs. The rest comes from the L3 domains of the kept CPUs first, then from the other free CPUs of the node.
func pickDedicatedKeeping(free []dbCluster.FreeCPU, node int64, count int64, held []int64) []int64 {
	slots := dedicatedSlots(free, node)
	var heldSlots []CPUSlot
	for _, slot := range slots {
		if slices.Contains(held, slot.CPU) {
			heldSlots = append(heldSlots, slot)
		}
	}

	kept := PickCPUs(heldSlots, min(int(count), len(heldSlots)), false)
	rest := int(count) - len(kept)
	if rest <= 0 {
		return kept
	}

	keptDomains := map[int64]bool{}
	for _, slot := range slots {
		if slices.Contains(kept, slot.CPU) {
			keptDomains[slot.L3Domain] = true
		}
	}

	var near []CPUSlot
	var far []CPUSlot
	for _, slot := range slots {
		switch {
		case slices.Contains(kept, slot.CPU):
		case keptDomains[slot.L3Domain]:
			near = append(near, slot)
		default:
			far = append(far, slot)
		}
	}

	if len(near) >= rest {
		return append(kept, PickCPUs(near, rest, false)...)
	}

	out := kept
	for _, slot := range near {
		out = append(out, slot.CPU)
	}

	return append(out, PickCPUs(far, rest-len(near), false)...)
}

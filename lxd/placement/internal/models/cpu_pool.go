package models

import (
	"slices"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// CPUPool is one pool of the CPUs of a member that a claim takes from.
type CPUPool interface {
	// Name returns the value of limits.cpu.pool for the pool.
	Name() string

	// Free returns the CPUs of the pool that node can still give out.
	Free(capacity dbCluster.MemberCapacity, node int64) int64

	// Held returns the CPUs of the pool in held on node.
	Held(held HeldCPUs, capacity dbCluster.MemberCapacity, node int64) int64

	// Take adds count CPUs of the pool on node to plan, the CPUs in held first.
	Take(plan *ClaimPlan, capacity dbCluster.MemberCapacity, node int64, count int64, held HeldCPUs)

	// Holds returns the CPUs of the pool in claim.
	Holds(claim dbCluster.InstanceClaim) int64

	// OnNodes reports whether the CPUs of the pool in claim are all on nodes. Empty nodes permit each node.
	OnNodes(claim dbCluster.InstanceClaim, nodes []int64) bool
}

// CPUPools returns the dedicated pool and the shared pool.
func CPUPools() []CPUPool {
	return []CPUPool{&dedicatedPool{}, sharedPool{}}
}

// PoolNamed returns the pool of name, "dedicated" or "shared", and nil for a different name.
func PoolNamed(name string) CPUPool {
	for _, pool := range CPUPools() {
		if pool.Name() == name {
			return pool
		}
	}

	return nil
}

// PoolOf returns the pool of claim: dedicated when it holds a dedicated CPU, else shared when it holds shared
// capacity. It returns nil for a claim without CPUs.
func PoolOf(claim dbCluster.InstanceClaim) CPUPool {
	switch {
	case len(claim.DedicatedCPUs) > 0:
		return &dedicatedPool{}
	case len(claim.SharedCPUs) > 0:
		return sharedPool{}
	}

	return nil
}

// PoolFor returns the pool that the CPU request pool asks for, and nil for a different value. prefer_dedicated keeps
// the dedicated pool of claim, and gives the shared pool if not.
func PoolFor(pool string, claim dbCluster.InstanceClaim) CPUPool {
	if pool != CPUPoolPreferDedicated {
		return PoolNamed(pool)
	}

	if len(claim.DedicatedCPUs) > 0 {
		return &dedicatedPool{}
	}

	return sharedPool{}
}

// CPUsOf returns the CPUs of claim in the two pools: its dedicated CPUs and its shared capacity.
func CPUsOf(claim dbCluster.InstanceClaim) int64 {
	var count int64
	for _, pool := range CPUPools() {
		count += pool.Holds(claim)
	}

	return count
}

// dedicatedPool gives CPU IDs that one instance holds exclusively.
type dedicatedPool struct {
	free []dbCluster.FreeCPU // The free dedicated CPUs that the plan did not take, after the first Take.
}

// Name returns "dedicated".
func (*dedicatedPool) Name() string {
	return CPUPoolDedicated
}

// Free returns the free dedicated CPUs of the member on node.
func (*dedicatedPool) Free(capacity dbCluster.MemberCapacity, node int64) int64 {
	var free int64
	for _, cpu := range capacity.DedicatedFree {
		if cpu.NUMANode == node {
			free++
		}
	}

	return free
}

// Held returns the dedicated CPUs in held on node.
func (*dedicatedPool) Held(held HeldCPUs, capacity dbCluster.MemberCapacity, node int64) int64 {
	var count int64
	for _, cpu := range held.Dedicated {
		if capacity.CPUNode[cpu] == node {
			count++
		}
	}

	return count
}

// Take adds count free dedicated CPUs of node to plan, from as few domains as possible at each cache level, the held
// CPUs first.
func (p *dedicatedPool) Take(plan *ClaimPlan, capacity dbCluster.MemberCapacity, node int64, count int64, held HeldCPUs) {
	if p.free == nil {
		p.free = slices.Clone(capacity.DedicatedFree)
	}

	cpus := pickDedicatedKeeping(p.free, node, count, held.Dedicated)
	p.free = slices.DeleteFunc(p.free, func(cpu dbCluster.FreeCPU) bool { return slices.Contains(cpus, cpu.CPU) })
	plan.DedicatedCPUs = append(plan.DedicatedCPUs, cpus...)
}

// Holds returns the dedicated CPUs of claim.
func (*dedicatedPool) Holds(claim dbCluster.InstanceClaim) int64 {
	return int64(len(claim.DedicatedCPUs))
}

// OnNodes reports whether the dedicated CPUs of claim are all on nodes.
func (*dedicatedPool) OnNodes(claim dbCluster.InstanceClaim, nodes []int64) bool {
	if len(nodes) == 0 {
		return true
	}

	for node := range claim.DedicatedOnNode {
		if !slices.Contains(nodes, node) {
			return false
		}
	}

	return true
}

// sharedPool gives a count of CPUs on a NUMA node that many instances share.
type sharedPool struct{}

// Name returns "shared".
func (sharedPool) Name() string {
	return CPUPoolShared
}

// Free returns the shared CPU capacity that node can still give out.
func (sharedPool) Free(capacity dbCluster.MemberCapacity, node int64) int64 {
	for _, shared := range capacity.Shared {
		if shared.NUMANode == node {
			return shared.Headroom()
		}
	}

	return 0
}

// Held returns the shared capacity in held on node.
func (sharedPool) Held(held HeldCPUs, _ dbCluster.MemberCapacity, node int64) int64 {
	return held.Shared[node]
}

// Take adds count of the shared capacity of node to plan.
func (sharedPool) Take(plan *ClaimPlan, capacity dbCluster.MemberCapacity, node int64, count int64, _ HeldCPUs) {
	plan.Units = append(plan.Units, PlannedUnit{
		InventoryID:  sharedInventoryID(capacity, node),
		ResourceType: dbCluster.ResourceTypeCPUShared,
		NUMANode:     node,
		Quantity:     count,
	})
}

// Holds returns the shared capacity of claim.
func (sharedPool) Holds(claim dbCluster.InstanceClaim) int64 {
	var count int64
	for _, shared := range claim.SharedCPUs {
		count += shared.Count
	}

	return count
}

// OnNodes reports whether the shared capacity of claim is all on nodes.
func (sharedPool) OnNodes(claim dbCluster.InstanceClaim, nodes []int64) bool {
	if len(nodes) == 0 {
		return true
	}

	for _, shared := range claim.SharedCPUs {
		if !slices.Contains(nodes, shared.NUMANode) {
			return false
		}
	}

	return true
}

// sharedInventoryID returns the ID of the cpu_shared inventory row of node.
func sharedInventoryID(capacity dbCluster.MemberCapacity, node int64) int64 {
	for _, shared := range capacity.Shared {
		if shared.NUMANode == node {
			return shared.InventoryID
		}
	}

	return 0
}

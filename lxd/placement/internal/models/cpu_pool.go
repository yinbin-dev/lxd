package models

import (
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// CPUPool is one pool of the CPUs of a member that a claim takes from.
type CPUPool interface {
	// Name returns the value of limits.cpu.pool for the pool.
	Name() string

	// Free returns the CPUs of the pool that node can still give out.
	Free(capacity dbCluster.MemberCapacity, node int64) int64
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

// dedicatedPool gives CPU IDs that one instance holds exclusively.
type dedicatedPool struct{}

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

package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// poolCapacity returns a member with dedicated CPUs 0-3 on node 0 and 4-7 on node 1, and 2 shared CPUs of headroom on
// each node.
func poolCapacity() dbCluster.MemberCapacity {
	capacity := dbCluster.MemberCapacity{CPUNode: map[int64]int64{}}
	for cpu := int64(0); cpu < 8; cpu++ {
		capacity.DedicatedFree = append(capacity.DedicatedFree, dbCluster.FreeCPU{
			CPU:         cpu,
			Core:        cpu,
			L2Domain:    cpu,
			CacheDomain: cpu - cpu%4,
			NUMANode:    cpu / 4,
		})
		capacity.CPUNode[cpu] = cpu / 4
	}

	for node := range int64(2) {
		capacity.Shared = append(capacity.Shared, dbCluster.SharedNode{
			InventoryID: 10 + node,
			NUMANode:    node,
			Limit:       2,
		})
	}

	return capacity
}

func TestPoolNamed(t *testing.T) {
	for _, name := range []string{CPUPoolDedicated, CPUPoolShared} {
		pool := PoolNamed(name)
		require.NotNil(t, pool, name)
		assert.Equal(t, name, pool.Name())
	}

	assert.Nil(t, PoolNamed(""))
	assert.Nil(t, PoolNamed(CPUPoolPreferDedicated))
}

func TestCPUPoolFree(t *testing.T) {
	capacity := poolCapacity()
	assert.Equal(t, int64(4), PoolNamed(CPUPoolDedicated).Free(capacity, 1))
	assert.Equal(t, int64(2), PoolNamed(CPUPoolShared).Free(capacity, 1))
	assert.Equal(t, int64(0), PoolNamed(CPUPoolDedicated).Free(capacity, 2))
	assert.Equal(t, int64(0), PoolNamed(CPUPoolShared).Free(capacity, 2))
}

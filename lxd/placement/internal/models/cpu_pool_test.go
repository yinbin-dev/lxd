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

func TestCPUPoolHeld(t *testing.T) {
	capacity := poolCapacity()
	held := HeldCPUs{Dedicated: []int64{0, 1, 4}, Shared: map[int64]int64{1: 2}}
	assert.Equal(t, int64(2), PoolNamed(CPUPoolDedicated).Held(held, capacity, 0))
	assert.Equal(t, int64(1), PoolNamed(CPUPoolDedicated).Held(held, capacity, 1))
	assert.Equal(t, int64(0), PoolNamed(CPUPoolShared).Held(held, capacity, 0))
	assert.Equal(t, int64(2), PoolNamed(CPUPoolShared).Held(held, capacity, 1))
}

func TestCPUPoolTake(t *testing.T) {
	capacity := poolCapacity()

	// The dedicated pool takes the held CPU first, and does not give a CPU of the plan two times.
	plan := &ClaimPlan{}
	dedicated := PoolNamed(CPUPoolDedicated)
	dedicated.Take(plan, capacity, 0, 2, HeldCPUs{Dedicated: []int64{3}})
	dedicated.Take(plan, capacity, 1, 1, HeldCPUs{})
	assert.Len(t, plan.DedicatedCPUs, 3)
	assert.Contains(t, plan.DedicatedCPUs, int64(3))
	onNode1 := 0
	for _, cpu := range plan.DedicatedCPUs {
		if capacity.CPUNode[cpu] == 1 {
			onNode1++
		}
	}

	assert.Equal(t, 1, onNode1)
	assert.Empty(t, plan.Units)

	// The shared pool takes a quantity of the cpu_shared row of the node.
	plan = &ClaimPlan{}
	PoolNamed(CPUPoolShared).Take(plan, capacity, 1, 2, HeldCPUs{})
	assert.Equal(t, []PlannedUnit{{InventoryID: 11, ResourceType: dbCluster.ResourceTypeCPUShared, NUMANode: 1, Quantity: 2}}, plan.Units)
	assert.Empty(t, plan.DedicatedCPUs)
}

func TestPoolOf(t *testing.T) {
	dedicated := dbCluster.InstanceClaim{DedicatedCPUs: []int64{0}}
	shared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 1}}}
	both := dbCluster.InstanceClaim{DedicatedCPUs: []int64{0}, SharedCPUs: shared.SharedCPUs}

	assert.Equal(t, CPUPoolDedicated, PoolOf(dedicated).Name())
	assert.Equal(t, CPUPoolShared, PoolOf(shared).Name())
	assert.Equal(t, CPUPoolDedicated, PoolOf(both).Name())
	assert.Nil(t, PoolOf(dbCluster.InstanceClaim{}))
}

func TestPoolFor(t *testing.T) {
	dedicated := dbCluster.InstanceClaim{DedicatedCPUs: []int64{0}}
	shared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 1}}}

	tests := []struct {
		name  string
		pool  string
		claim dbCluster.InstanceClaim
		want  string
	}{
		{name: "Dedicated", pool: CPUPoolDedicated, claim: shared, want: CPUPoolDedicated},
		{name: "Shared", pool: CPUPoolShared, claim: dedicated, want: CPUPoolShared},
		{name: "prefer_dedicated keeps dedicated", pool: CPUPoolPreferDedicated, claim: dedicated, want: CPUPoolDedicated},
		{name: "prefer_dedicated keeps shared", pool: CPUPoolPreferDedicated, claim: shared, want: CPUPoolShared},
		{name: "prefer_dedicated without CPUs", pool: CPUPoolPreferDedicated, want: CPUPoolShared},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, PoolFor(tt.pool, tt.claim).Name())
		})
	}

	assert.Nil(t, PoolFor("", dedicated))
}

func TestCPUPoolHolds(t *testing.T) {
	claim := dbCluster.InstanceClaim{
		DedicatedCPUs:   []int64{0, 1},
		DedicatedOnNode: map[int64]int64{0: 2},
		SharedCPUs:      []dbCluster.NodeCount{{NUMANode: 1, Count: 3}, {NUMANode: 2, Count: 1}},
	}

	assert.Equal(t, int64(2), PoolNamed(CPUPoolDedicated).Holds(claim))
	assert.Equal(t, int64(4), PoolNamed(CPUPoolShared).Holds(claim))
	assert.Equal(t, int64(6), CPUsOf(claim))
	assert.Equal(t, int64(0), CPUsOf(dbCluster.InstanceClaim{}))
}

func TestCPUPoolOnNodes(t *testing.T) {
	claim := dbCluster.InstanceClaim{
		DedicatedCPUs:   []int64{0, 1},
		DedicatedOnNode: map[int64]int64{0: 2},
		SharedCPUs:      []dbCluster.NodeCount{{NUMANode: 1, Count: 3}},
	}

	dedicated := PoolNamed(CPUPoolDedicated)
	shared := PoolNamed(CPUPoolShared)
	assert.True(t, dedicated.OnNodes(claim, nil))
	assert.True(t, shared.OnNodes(claim, nil))
	assert.True(t, dedicated.OnNodes(claim, []int64{0}))
	assert.False(t, shared.OnNodes(claim, []int64{0}))
	assert.False(t, dedicated.OnNodes(claim, []int64{1}))
	assert.True(t, shared.OnNodes(claim, []int64{1}))
}

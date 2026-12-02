package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/inventory"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
)

func TestDevicesWithoutNUMANode(t *testing.T) {
	gpus := &api.ResourcesGPU{Cards: []api.ResourcesGPUCard{{PCIAddress: "0000:01:00.0"}, {PCIAddress: "0000:81:00.0"}}}
	network := &api.ResourcesNetwork{Cards: []api.ResourcesNetworkCard{{PCIAddress: "0000:41:00.0"}, {PCIAddress: ""}}}
	hasNUMANode := func(pciAddress string) (bool, error) { return pciAddress == "0000:81:00.0", nil }

	counts, err := devicesWithoutNUMANode(gpus, network, 2, hasNUMANode)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu": 1, "nic": 1}, counts)

	// On a member with one NUMA node, node 0 is correct, and nothing counts.
	counts, err = devicesWithoutNUMANode(gpus, network, 1, hasNUMANode)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu": 0, "nic": 0}, counts)
}

func TestNumaNodeCount(t *testing.T) {
	cpu := &api.ResourcesCPU{
		Sockets: []api.ResourcesCPUSocket{{
			Cores: []api.ResourcesCPUCore{
				{Threads: []api.ResourcesCPUThread{{NUMANode: 0}, {NUMANode: 0}}},
				{Threads: []api.ResourcesCPUThread{{NUMANode: 1}}},
			},
		}},
	}

	assert.Equal(t, 2, numaNodeCount(cpu))
	assert.Equal(t, 0, numaNodeCount(&api.ResourcesCPU{}))
}

func TestSameCPUClassification(t *testing.T) {
	classification := inventory.CPUClassification{
		CPUs: []dbCluster.CPURow{
			{CPU: 0, Core: 0, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUDedicated},
			{CPU: 1, Core: 0, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUShared},
		},
		Shared: []dbCluster.InventoryRow{{GroupKey: "numa0", Capacity: 1, Overcommit: 100}},
	}

	cpus := append([]dbCluster.CPURow{}, classification.CPUs...)
	shared := append([]dbCluster.InventoryRow{}, classification.Shared...)
	assert.True(t, sameCPUClassification(cpus, shared, classification))

	// A different pool, a different overcommit, and a different count each differ.
	cpus[1].Pool = dbCluster.ResourceTypeCPUDedicated
	assert.False(t, sameCPUClassification(cpus, shared, classification))

	cpus[1].Pool = dbCluster.ResourceTypeCPUShared
	shared[0].Overcommit = 200
	assert.False(t, sameCPUClassification(cpus, shared, classification))

	assert.False(t, sameCPUClassification(cpus[:1], classification.Shared, classification))

	// The stored cpu_shared rows are in text order of their group key, and a member with 11 NUMA nodes still agrees.
	classification.Shared = nil
	for node := range int64(11) {
		classification.Shared = append(classification.Shared, dbCluster.InventoryRow{
			GroupKey:   fmt.Sprintf("numa%d", node),
			NUMANode:   node,
			Capacity:   1,
			Overcommit: 100,
		})
	}

	shared = slices.Clone(classification.Shared)
	slices.SortFunc(shared, func(a dbCluster.InventoryRow, b dbCluster.InventoryRow) int {
		return strings.Compare(a.GroupKey, b.GroupKey)
	})
	assert.Equal(t, "numa10", shared[2].GroupKey)
	assert.True(t, sameCPUClassification(classification.CPUs, shared, classification))
}

func TestStoredCPUClassification(t *testing.T) {
	// Core 0 has an excluded CPU, thus CPU 1 is an orphan in the shared pool. Core 2 is whole.
	cpus := []dbCluster.CPURow{
		{CPU: 0, Core: 0, Pool: dbCluster.ResourceTypeCPUExcluded},
		{CPU: 1, Core: 0, Pool: dbCluster.ResourceTypeCPUShared},
		{CPU: 2, Core: 2, Pool: dbCluster.ResourceTypeCPUShared},
		{CPU: 3, Core: 2, Pool: dbCluster.ResourceTypeCPUShared},
	}

	stored := storedCPUClassification(cpus, nil, inventory.CPUClassification{TopologyUsable: false})
	assert.Equal(t, 1, stored.Orphans)
	assert.True(t, stored.TopologyUsable)
	assert.Equal(t, cpus, stored.CPUs)

	// Stored cores with one CPU each come from a host without usable core topology, or from a host without SMT.
	single := []dbCluster.CPURow{
		{CPU: 0, Core: 0, Pool: dbCluster.ResourceTypeCPUShared},
		{CPU: 1, Core: 1, Pool: dbCluster.ResourceTypeCPUShared},
	}

	assert.False(t, storedCPUClassification(single, nil, inventory.CPUClassification{TopologyUsable: false}).TopologyUsable)
	assert.True(t, storedCPUClassification(single, nil, inventory.CPUClassification{CPUs: single, TopologyUsable: true}).TopologyUsable)
	assert.False(t, storedCPUClassification(single, nil, inventory.CPUClassification{CPUs: cpus, TopologyUsable: true}).TopologyUsable)
}

func TestRetryPlacementHoldClear(t *testing.T) {
	cluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	ctx := context.Background()
	s := &state.State{DB: &db.DB{Cluster: cluster}}
	holdOf := func() bool {
		var hold bool
		err := cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
			member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
			hold = member.PlacementHold
			return err
		})
		require.NoError(t, err)
		return hold
	}

	err := cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return tx.SetNodePlacementHold(ctx, tx.GetNodeID(), true)
	})
	require.NoError(t, err)

	// Without a failed clear, the retry keeps the hold.
	require.NoError(t, retryPlacementHoldClear(ctx, s, time.Now()))
	assert.True(t, holdOf())

	// After a failed clear, the retry clears the hold.
	placementHoldChange.clearFailed = true
	require.NoError(t, retryPlacementHoldClear(ctx, s, time.Now()))
	assert.False(t, holdOf())
	assert.False(t, placementHoldChange.clearFailed)
}

func TestLocalClaimStateStoppedChanges(t *testing.T) {
	// Instance 1 has a claim and a hold, 2 has a claim, 3 has a hold, 4 has nothing, and 5 has a CPU warning.
	claimState := localClaimState{
		claimed:     map[int]bool{1: true, 2: true},
		held:        map[int]bool{1: true, 3: true},
		applyFailed: map[int]bool{5: true},
	}

	tests := []struct {
		instanceID int
		dueToStart bool
		holdOn     bool
		want       bool
	}{
		{instanceID: 1, holdOn: true, want: false},
		{instanceID: 2, holdOn: true, want: true},
		{instanceID: 3, holdOn: true, want: true},
		{instanceID: 4, holdOn: true, want: false},
		{instanceID: 1, holdOn: false, want: true},
		{instanceID: 4, holdOn: false, want: false},
		{instanceID: 2, dueToStart: true, holdOn: true, want: false},
		{instanceID: 5, dueToStart: true, holdOn: true, want: true},
	}

	for _, test := range tests {
		got := claimState.stoppedChanges(test.instanceID, test.dueToStart, test.holdOn)
		assert.Equal(t, test.want, got, "instance %d, due to start %v, hold on %v", test.instanceID, test.dueToStart, test.holdOn)
	}
}

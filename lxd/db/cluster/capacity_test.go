//go:build linux && cgo && !agent

package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetMemberCapacity(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{
		{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa1", NUMANode: 1, Capacity: 2, Attributes: `{"vendor":"10de","product":"2331"}`},
	}))

	// Node 0: core 0 (CPUs 0, 4) dedicated, core 1 (CPUs 1, 5) shared. Node 1: cores 2 and 3 dedicated.
	cpus := []CPURow{
		{
			CPU:         0,
			Core:        0,
			L2Domain:    0,
			CacheDomain: 0,
			NUMANode:    0,
			Pool:        ResourceTypeCPUDedicated,
		},
		{
			CPU:         4,
			Core:        0,
			L2Domain:    0,
			CacheDomain: 0,
			NUMANode:    0,
			Pool:        ResourceTypeCPUDedicated,
		},
		{
			CPU:         1,
			Core:        1,
			L2Domain:    1,
			CacheDomain: 0,
			NUMANode:    0,
			Pool:        ResourceTypeCPUShared,
		},
		{
			CPU:         5,
			Core:        1,
			L2Domain:    1,
			CacheDomain: 0,
			NUMANode:    0,
			Pool:        ResourceTypeCPUShared,
		},
		{
			CPU:         2,
			Core:        2,
			L2Domain:    2,
			CacheDomain: 2,
			NUMANode:    1,
			Pool:        ResourceTypeCPUDedicated,
		},
		{
			CPU:         6,
			Core:        2,
			L2Domain:    2,
			CacheDomain: 2,
			NUMANode:    1,
			Pool:        ResourceTypeCPUDedicated,
		},
		{
			CPU:         3,
			Core:        3,
			L2Domain:    3,
			CacheDomain: 2,
			NUMANode:    1,
			Pool:        ResourceTypeCPUDedicated,
		},
		{
			CPU:         7,
			Core:        3,
			L2Domain:    3,
			CacheDomain: 2,
			NUMANode:    1,
			Pool:        ResourceTypeCPUDedicated,
		},
	}

	shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", NUMANode: 0, Capacity: 2, Overcommit: 150}}
	require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, cpus, shared))

	_, err = tx.ExecContext(ctx, `UPDATE nodes_cpus SET instance_id = 1 WHERE cpu = 6`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT id, 1, 1, 'gpu0' FROM nodes_resource_inventory WHERE resource_type_id = 2`)
	require.NoError(t, err)

	capacity, err := GetMemberCapacity(ctx, tx, 1)
	require.NoError(t, err)

	require.Len(t, capacity.Devices, 1)
	assert.Equal(t, "10de", capacity.Devices[0].Vendor)
	assert.Equal(t, int64(1), capacity.Devices[0].Free())

	assert.True(t, capacity.Classified)
	assert.Equal(t, int64(6), capacity.DedicatedTotal)
	assert.Equal(t, []FreeCPU{
		{
			CPU:         0,
			Core:        0,
			L2Domain:    0,
			CacheDomain: 0,
			NUMANode:    0,
		},
		{
			CPU:         4,
			Core:        0,
			L2Domain:    0,
			CacheDomain: 0,
			NUMANode:    0,
		},
		{
			CPU:         2,
			Core:        2,
			L2Domain:    2,
			CacheDomain: 2,
			NUMANode:    1,
		},
		{
			CPU:         3,
			Core:        3,
			L2Domain:    3,
			CacheDomain: 2,
			NUMANode:    1,
		},
		{
			CPU:         7,
			Core:        3,
			L2Domain:    3,
			CacheDomain: 2,
			NUMANode:    1,
		},
	}, capacity.DedicatedFree)

	require.Len(t, capacity.Shared, 1)
	assert.Equal(t, int64(3), capacity.Shared[0].Headroom())
	assert.Equal(t, map[int64]int64{1: 1}, capacity.NodeLoad)
}

func TestGetClusterDeviceUnits(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	for _, nodeID := range []int64{1, 2} {
		require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, nodeID, []InventoryRow{
			{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa0", Capacity: 2, Attributes: `{"vendor":"10de","product":"2331"}`},
		}))
	}

	rows, err := GetNodeResourceInventory(ctx, tx, 2)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device) VALUES (?, 1, 1, 'gpu0')`, rows[0].ID)
	require.NoError(t, err)

	// The rows come in the order of the members that the caller gives, with their use.
	units, err := GetClusterDeviceUnits(ctx, tx, []int64{2, 1})
	require.NoError(t, err)
	require.Len(t, units, 2)
	assert.Equal(t, int64(2), units[0].NodeID)
	assert.Equal(t, int64(1), units[0].Used)
	assert.Equal(t, "10de", units[0].Vendor)
	assert.Equal(t, int64(1), units[1].NodeID)
	assert.Equal(t, int64(0), units[1].Used)

	units, err = GetClusterDeviceUnits(ctx, tx, nil)
	require.NoError(t, err)
	assert.Empty(t, units)
}

func TestGetMembersCapacity(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 2, []InventoryRow{
		{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa0", Capacity: 2, Attributes: `{"vendor":"10de","product":"2331"}`},
	}))

	require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, []CPURow{
		{CPU: 0, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
		{CPU: 1, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
	}, nil))

	_, err = tx.ExecContext(ctx, `UPDATE nodes_cpus SET instance_id = 1 WHERE cpu = 1`)
	require.NoError(t, err)

	// Each member gets its own capacity, and a member without rows gets an empty capacity.
	capacities, err := GetMembersCapacity(ctx, tx, []int64{1, 2, 3})
	require.NoError(t, err)
	require.Len(t, capacities, 3)

	assert.True(t, capacities[1].Classified)
	assert.Empty(t, capacities[1].Devices)
	assert.Equal(t, int64(2), capacities[1].DedicatedTotal)
	assert.Equal(t, []FreeCPU{{CPU: 0}}, capacities[1].DedicatedFree)
	assert.Equal(t, map[int64]int64{0: 1}, capacities[1].NodeLoad)

	assert.False(t, capacities[2].Classified)
	require.Len(t, capacities[2].Devices, 1)
	assert.Equal(t, int64(2), capacities[2].Devices[0].Free())
	assert.Empty(t, capacities[2].NodeLoad)

	assert.Equal(t, int64(3), capacities[3].NodeID)
	assert.False(t, capacities[3].Classified)

	capacities, err = GetMembersCapacity(ctx, tx, nil)
	require.NoError(t, err)
	assert.Empty(t, capacities)

	// A row whose attributes are not valid JSON fails the read.
	_, err = tx.ExecContext(ctx, `UPDATE nodes_resource_inventory SET attributes = '{' WHERE node_id = 2`)
	require.NoError(t, err)

	_, err = GetMembersCapacity(ctx, tx, []int64{2})
	require.ErrorContains(t, err, "Failed parsing the attributes of inventory row")

	_, err = GetClusterDeviceUnits(ctx, tx, []int64{2})
	require.ErrorContains(t, err, "Failed parsing the attributes of inventory row")
}

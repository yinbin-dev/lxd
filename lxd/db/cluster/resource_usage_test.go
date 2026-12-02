//go:build linux && cgo && !agent

package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db/query"
)

func TestGetNodeResourceUsage(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa0", NUMANode: 0, Capacity: 8},
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa1", NUMANode: 1, Capacity: 8},
	}))

	_, err = tx.ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT id, 1, 1, 'eth0' FROM nodes_resource_inventory WHERE group_key = 'numa0'`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT id, 1, 1, 'eth1' FROM nodes_resource_inventory WHERE group_key = 'numa0'`)
	require.NoError(t, err)

	rows, err := GetNodeResourceInventory(ctx, tx, 1)
	require.NoError(t, err)

	usage, err := GetNodeResourceUsage(ctx, tx, 1)
	require.NoError(t, err)
	assert.Equal(t, map[int64]int64{rows[0].ID: 2}, usage)
}

func TestInventoryRowLimit(t *testing.T) {
	assert.Equal(t, int64(13), InventoryRow{Capacity: 9, Overcommit: 150}.Limit())
	assert.Equal(t, int64(115), InventoryRow{Capacity: 100, Overcommit: 115}.Limit())
	assert.Equal(t, int64(1), InventoryRow{Capacity: 1, Overcommit: 100}.Limit())
}

func TestClaimAndReleaseUnits(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	cpus := []CPURow{
		{CPU: 0, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
		{CPU: 1, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
		{CPU: 2, Core: 2, NUMANode: 0, Pool: ResourceTypeCPUShared},
	}

	shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 9, Overcommit: 150}}
	require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, cpus, shared))

	rows, err := GetNodeResourceInventory(ctx, tx, 1, ResourceTypeCPUShared)
	require.NoError(t, err)
	sharedID := rows[0].ID

	require.Error(t, ClaimUnits(ctx, tx, sharedID, 0, 1, ""))
	require.Error(t, ClaimUnits(ctx, tx, sharedID, -1, 1, ""))

	// The limit of 9 CPUs at 150% is 13.
	require.NoError(t, ClaimUnits(ctx, tx, sharedID, 13, 1, ""))
	require.Error(t, ClaimUnits(ctx, tx, sharedID, 1, 1, ""))

	require.NoError(t, ClaimDedicatedCPUs(ctx, tx, 1, 1, []int64{0, 1}))
	require.Error(t, ClaimDedicatedCPUs(ctx, tx, 1, 1, []int64{0}))
	require.Error(t, ClaimDedicatedCPUs(ctx, tx, 1, 1, []int64{2}))

	require.NoError(t, ReleaseInstanceClaims(ctx, tx, 1))
	hasClaims, err := NodeHasCPUClaims(ctx, tx, 1)
	require.NoError(t, err)
	assert.False(t, hasClaims)
}

func TestReleaseInstanceClaimsOffNode(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	for _, nodeID := range []int64{1, 2} {
		require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, nodeID, []CPURow{{CPU: 0, Pool: ResourceTypeCPUDedicated}}, nil))
		require.NoError(t, ClaimDedicatedCPUs(ctx, tx, nodeID, 1, []int64{0}))
	}

	// The instance moves to member 2. Its claim on member 1 goes, and its claim on member 2 stays.
	require.NoError(t, ReleaseInstanceClaimsOffNode(ctx, tx, 1, 2))

	on1, err := NodeHasCPUClaims(ctx, tx, 1)
	require.NoError(t, err)
	on2, err := NodeHasCPUClaims(ctx, tx, 2)
	require.NoError(t, err)
	assert.False(t, on1)
	assert.True(t, on2)
}

func TestReleaseInstanceClaimsOnNode(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	for _, nodeID := range []int64{1, 2} {
		shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 4, Overcommit: 100}}
		require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, nodeID, []CPURow{{CPU: 0, Pool: ResourceTypeCPUDedicated}}, shared))
		require.NoError(t, ClaimDedicatedCPUs(ctx, tx, nodeID, 1, []int64{0}))

		rows, err := GetNodeResourceInventory(ctx, tx, nodeID, ResourceTypeCPUShared)
		require.NoError(t, err)
		require.NoError(t, ClaimUnits(ctx, tx, rows[0].ID, 2, 1, ""))
	}

	// The instance stops on member 1, during a move to member 2. Its claim on member 1 goes, and its claim on member 2 stays.
	require.NoError(t, ReleaseInstanceClaimsOnNode(ctx, tx, 1, 1))

	on1, err := NodeHasCPUClaims(ctx, tx, 1)
	require.NoError(t, err)
	on2, err := NodeHasCPUClaims(ctx, tx, 2)
	require.NoError(t, err)
	assert.False(t, on1)
	assert.True(t, on2)

	var usageNodes []int64
	err = query.Scan(ctx, tx, `SELECT nodes_resource_inventory.node_id FROM instance_resource_usage JOIN nodes_resource_inventory ON nodes_resource_inventory.id = instance_resource_usage.node_resource_inventory_id`, func(scan func(dest ...any) error) error {
		var nodeID int64
		err := scan(&nodeID)
		usageNodes = append(usageNodes, nodeID)
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, usageNodes)
}

func TestForeignInstanceClaims(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (2, 2, 'c2', 1, 0, 1, '')`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	for _, nodeID := range []int64{1, 2} {
		shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 4, Overcommit: 100}}
		require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, nodeID, []CPURow{{CPU: 0, Pool: ResourceTypeCPUDedicated}}, shared))
	}

	// Instance 1 is on member 1, and holds a dedicated CPU on member 2. Instance 2 is on member 2, and holds shared
	// capacity on member 1 and on member 2.
	require.NoError(t, ClaimDedicatedCPUs(ctx, tx, 2, 1, []int64{0}))
	for _, nodeID := range []int64{1, 2} {
		rows, err := GetNodeResourceInventory(ctx, tx, nodeID, ResourceTypeCPUShared)
		require.NoError(t, err)
		require.NoError(t, ClaimUnits(ctx, tx, rows[0].ID, 1, 2, ""))
	}

	nodes, err := GetInstanceClaimNodesOffNode(ctx, tx, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, nodes)

	nodes, err = GetInstanceClaimNodesOffNode(ctx, tx, 2, 2)
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, nodes)

	foreign, err := GetForeignInstanceClaims(ctx, tx, 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, foreign)

	foreign, err = GetForeignInstanceClaims(ctx, tx, 2)
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, foreign)

	// After the releases, no member holds a foreign claim.
	require.NoError(t, ReleaseInstanceClaimsOnNode(ctx, tx, 1, 2))
	require.NoError(t, ReleaseInstanceClaimsOnNode(ctx, tx, 2, 1))
	foreign, err = GetForeignInstanceClaims(ctx, tx, 1)
	require.NoError(t, err)
	assert.Empty(t, foreign)
	nodes, err = GetInstanceClaimNodesOffNode(ctx, tx, 1, 1)
	require.NoError(t, err)
	assert.Empty(t, nodes)
}

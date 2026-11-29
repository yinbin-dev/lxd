//go:build linux && cgo && !agent

package cluster

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newInventoryTestDB returns a database with the cluster schema, one member with ID 1, and one instance with ID 1.
func newInventoryTestDB(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })

	err = EnsureSchema(db, "1.2.3.4:666", t.TempDir(), uuid.New().String())
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, 1, 'c1', 1, 0, 1, '')`)
	require.NoError(t, err)

	return db
}

func TestReplaceNodeDeviceInventory(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	gi := int64(1)
	ci := int64(0)
	first := []InventoryRow{
		{ResourceType: ResourceTypeGPUMIG, GroupKey: "MIG-a", PCIAddress: "0000:01:00.0", MIGGI: &gi, MIGCI: &ci, NUMANode: 0, Capacity: 1},
		{ResourceType: ResourceTypeGPUMIG, GroupKey: "MIG-b", PCIAddress: "0000:01:00.0", MIGGI: &gi, MIGCI: &ci, NUMANode: 0, Capacity: 1},
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa1", NUMANode: 1, Capacity: 8},
	}

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, first))
	require.NoError(t, tx.Commit())

	// An instance holds MIG-a, and the member no longer reports MIG-a or MIG-b.
	_, err = db.Exec(`INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT id, 1, 1, 'gpu0' FROM nodes_resource_inventory WHERE group_key = 'MIG-a'`)
	require.NoError(t, err)

	second := []InventoryRow{
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa1", NUMANode: 1, Capacity: 16},
	}

	tx, err = db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, second))
	rows, err := GetNodeResourceInventory(ctx, tx, 1)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	got := map[string]int64{}
	for _, row := range rows {
		got[row.GroupKey] = row.Capacity
		assert.Equal(t, int64(100), row.Overcommit)
		assert.Equal(t, "{}", row.Attributes)
	}

	// MIG-a stays with capacity 0 for its holder, MIG-b is gone, and the NIC row is updated in place.
	assert.Equal(t, map[string]int64{"MIG-a": 0, "numa1": 16}, got)
}

func TestReplaceNodeDeviceInventoryBatches(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	// The rows need more than one statement of maxStatementParams parameters.
	rows := make([]InventoryRow, 0, 250)
	for i := range 250 {
		rows = append(rows, InventoryRow{ResourceType: ResourceTypeNICAccel, GroupKey: fmt.Sprintf("numa%d", i), NUMANode: int64(i), Capacity: 1})
	}

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, rows))
	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, rows))

	got, err := GetNodeResourceInventory(ctx, tx, 1)
	require.NoError(t, err)
	assert.Len(t, got, 250)

	rows[7].Capacity = 4
	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, rows[:10]))

	got, err = GetNodeResourceInventory(ctx, tx, 1)
	require.NoError(t, err)
	require.Len(t, got, 10)
	for _, row := range got {
		want := int64(1)
		if row.GroupKey == "numa7" {
			want = 4
		}

		assert.Equal(t, want, row.Capacity, row.GroupKey)
	}
}

func TestReplaceNodeDeviceInventoryRejectsCPUTypes(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	err = ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 4}})
	require.Error(t, err)
}

func TestGetNodeResourceInventoryFiltersTypes(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{
		{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa1", NUMANode: 1, Capacity: 2},
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa1", NUMANode: 1, Capacity: 8},
	}))

	rows, err := GetNodeResourceInventory(ctx, tx, 1, ResourceTypeNICAccel)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, ResourceTypeNICAccel, rows[0].ResourceType)
}

func TestGetClusterResourceInventory(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	_, err = tx.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{{ResourceType: ResourceTypeNICAccel, GroupKey: "numa0", Capacity: 8}}))
	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 2, []InventoryRow{
		{ResourceType: ResourceTypeNICAccel, GroupKey: "numa1", NUMANode: 1, Capacity: 8},
		{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa0", Capacity: 2},
	}))

	_, err = tx.ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT id, 2, 1, 'eth0' FROM nodes_resource_inventory WHERE node_id = 1`)
	require.NoError(t, err)

	inventory, usage, err := GetClusterResourceInventory(ctx, tx)
	require.NoError(t, err)
	require.Len(t, inventory[1], 1)
	require.Len(t, inventory[2], 2)

	for nodeID, rows := range inventory {
		want, err := GetNodeResourceInventory(ctx, tx, nodeID)
		require.NoError(t, err)
		assert.Equal(t, want, rows)

		wantUsage, err := GetNodeResourceUsage(ctx, tx, nodeID)
		require.NoError(t, err)
		for _, row := range rows {
			assert.Equal(t, wantUsage[row.ID], usage[row.ID])
		}
	}

	assert.Equal(t, map[int64]int64{inventory[1][0].ID: 2}, usage)
}

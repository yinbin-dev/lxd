//go:build linux && cgo && !agent

package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplaceNodeCPUClassification(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	cpus := []CPURow{
		{
			CPU:         0,
			Core:        0,
			L2Domain:    0,
			CacheDomain: 0,
			NUMANode:    0,
			Pool:        ResourceTypeCPUReserved,
		},
		{
			CPU:         1,
			Core:        1,
			L2Domain:    0,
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
			CPU:         3,
			Core:        2,
			L2Domain:    2,
			CacheDomain: 2,
			NUMANode:    1,
			Pool:        ResourceTypeCPUDedicated,
		},
	}

	shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", NUMANode: 0, Capacity: 1, Overcommit: 150}}

	for range 2 {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, cpus, shared))
		require.NoError(t, tx.Commit())
	}

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	got, err := GetNodeCPUs(ctx, tx, 1)
	require.NoError(t, err)
	assert.Equal(t, cpus, got)

	inventory, err := GetNodeResourceInventory(ctx, tx, 1, ResourceTypeCPUShared)
	require.NoError(t, err)
	require.Len(t, inventory, 1)
	assert.Equal(t, int64(150), inventory[0].Overcommit)

	hasClaims, err := NodeHasCPUClaims(ctx, tx, 1)
	require.NoError(t, err)
	assert.False(t, hasClaims)

	_, err = tx.ExecContext(ctx, `UPDATE nodes_cpus SET instance_id = 1 WHERE cpu = 2`)
	require.NoError(t, err)

	hasClaims, err = NodeHasCPUClaims(ctx, tx, 1)
	require.NoError(t, err)
	assert.True(t, hasClaims)

	// A claim on the member keeps the classification.
	require.Error(t, ReplaceNodeCPUClassification(ctx, tx, 1, cpus, shared))
}

func TestReplaceNodeCPUClassificationBatches(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	// The CPUs need more than one statement of maxStatementParams parameters.
	cpus := make([]CPURow, 0, 512)
	for i := range int64(512) {
		cpus = append(cpus, CPURow{
			CPU:         i,
			Core:        i,
			L2Domain:    i / 4 * 4,
			CacheDomain: i / 64 * 64,
			NUMANode:    i / 256,
			Pool:        ResourceTypeCPUDedicated,
		})
	}

	require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, cpus, nil))

	got, err := GetNodeCPUs(ctx, tx, 1)
	require.NoError(t, err)
	assert.Equal(t, cpus, got)
}

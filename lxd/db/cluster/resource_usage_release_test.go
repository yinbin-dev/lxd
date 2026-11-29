package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReleaseInstanceClaimOnOneMember(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	_, err := db.ExecContext(ctx, `INSERT INTO nodes (id, name, description, address, schema, api_extensions, arch) VALUES (2, 'n2', '', '10.0.0.2', 1, 1, 2)`)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	// During a move, instance 1 holds a dedicated CPU, shared capacity, and a GPU on the two members.
	for _, nodeID := range []int64{1, 2} {
		shared := []InventoryRow{{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 4, Overcommit: 100}}
		require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, nodeID, []CPURow{{CPU: 0, Pool: ResourceTypeCPUDedicated}}, shared))
		require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, nodeID, []InventoryRow{{ResourceType: ResourceTypeGPUPhysical, GroupKey: "gpu", Capacity: 1}}))
		require.NoError(t, ClaimDedicatedCPUs(ctx, tx, nodeID, 1, []int64{0}))

		rows, err := GetNodeResourceInventory(ctx, tx, nodeID)
		require.NoError(t, err)
		for _, row := range rows {
			device := ""
			if row.ResourceType == ResourceTypeGPUPhysical {
				device = "gpu0"
			}

			require.NoError(t, ClaimUnits(ctx, tx, row.ID, 1, 1, device))
		}
	}

	// A release on member 1 keeps the claim on member 2.
	require.NoError(t, ReleaseInstanceDeviceClaim(ctx, tx, 1, 1, "gpu0"))
	require.NoError(t, ReleaseInstanceCPUClaim(ctx, tx, 1, 1))

	on1, err := GetInstanceClaim(ctx, tx, 1, 1)
	require.NoError(t, err)
	assert.True(t, on1.IsEmpty())

	on2, err := GetInstanceClaim(ctx, tx, 2, 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{0}, on2.DedicatedCPUs)
	assert.Contains(t, on2.Devices, "gpu0")
	assert.NotEmpty(t, on2.SharedCPUs)
}

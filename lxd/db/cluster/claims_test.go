//go:build linux && cgo && !agent

package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetInstanceClaim(t *testing.T) {
	db := newInventoryTestDB(t)
	ctx := t.Context()

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	t.Cleanup(func() { _ = tx.Rollback() })

	require.NoError(t, ReplaceNodeDeviceInventory(ctx, tx, 1, []InventoryRow{
		{ResourceType: ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa1", NUMANode: 1, Capacity: 1},
	}))
	require.NoError(t, ReplaceNodeCPUClassification(ctx, tx, 1, []CPURow{
		{CPU: 0, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
		{CPU: 1, Core: 0, NUMANode: 0, Pool: ResourceTypeCPUDedicated},
	}, []InventoryRow{
		{ResourceType: ResourceTypeCPUShared, GroupKey: "numa0", NUMANode: 0, Capacity: 8, Overcommit: 100},
		{ResourceType: ResourceTypeCPUShared, GroupKey: "numa1", NUMANode: 1, Capacity: 8, Overcommit: 100},
	}))

	inventory, err := GetNodeResourceInventory(ctx, tx, 1)
	require.NoError(t, err)
	var gpuRowID int64
	for _, row := range inventory {
		switch row.GroupKey {
		case "10de:2331@numa1":
			gpuRowID = row.ID
			require.NoError(t, ClaimUnits(ctx, tx, row.ID, 1, 1, "gpu0"))
		case "numa0":
			require.NoError(t, ClaimUnits(ctx, tx, row.ID, 4, 1, ""))
		case "numa1":
			require.NoError(t, ClaimUnits(ctx, tx, row.ID, 2, 1, ""))
		}
	}

	require.NoError(t, ClaimDedicatedCPUs(ctx, tx, 1, 1, []int64{0, 1}))

	claim, err := GetInstanceClaim(ctx, tx, 1, 1)
	require.NoError(t, err)

	assert.Equal(t, []int64{0, 1}, claim.DedicatedCPUs)
	assert.Equal(t, map[int64]int64{0: 2}, claim.DedicatedOnNode)
	assert.Equal(t, map[string]DeviceClaim{"gpu0": {ResourceType: ResourceTypeGPUPhysical, NUMANode: 1, InventoryID: gpuRowID}}, claim.Devices)

	// The GPU is on node 1, so node 1 comes first.
	assert.Equal(t, []NodeCount{{NUMANode: 1, Count: 2}, {NUMANode: 0, Count: 4}}, claim.SharedCPUs)

	empty, err := GetInstanceClaim(ctx, tx, 1, 2)
	require.NoError(t, err)
	assert.True(t, empty.IsEmpty())
}

func TestInstanceClaimNCountsDedicatedCPUs(t *testing.T) {
	// GPUs on nodes 0 and 1, and the dedicated CPUs on node 1: node 1 holds the most CPUs of the claim.
	claim := InstanceClaim{
		DedicatedCPUs:   []int64{8, 9, 10, 11},
		DedicatedOnNode: map[int64]int64{1: 4},
		Devices: map[string]DeviceClaim{
			"gpu0": {ResourceType: ResourceTypeGPUPhysical, NUMANode: 0},
			"gpu1": {ResourceType: ResourceTypeGPUPhysical, NUMANode: 1},
		},
	}

	n, ok := claim.N()
	assert.True(t, ok)
	assert.Equal(t, int64(1), n)
}

func TestInstanceClaimNFamilyOrder(t *testing.T) {
	tests := []struct {
		name    string
		devices map[string]DeviceClaim
		want    int64
		ok      bool
	}{
		{name: "No accelerator"},
		{
			name: "A GPU comes before a NIC with more CPUs",
			devices: map[string]DeviceClaim{
				"gpu0": {ResourceType: ResourceTypeGPUMIG, NUMANode: 0},
				"nic0": {ResourceType: ResourceTypeNICAccel, NUMANode: 1},
			},
			want: 0,
			ok:   true,
		},
		{
			name: "A NIC without a GPU",
			devices: map[string]DeviceClaim{
				"nic0": {ResourceType: ResourceTypeNICAccel, NUMANode: 1},
			},
			want: 1,
			ok:   true,
		},
		{
			name: "A resource type outside the device families",
			devices: map[string]DeviceClaim{
				"cpu0": {ResourceType: ResourceTypeCPUShared, NUMANode: 0},
				"nic0": {ResourceType: ResourceTypeNICAccel, NUMANode: 1},
			},
			want: 1,
			ok:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claim := InstanceClaim{
				SharedCPUs: []NodeCount{{NUMANode: 1, Count: 4}},
				Devices:    tt.devices,
			}

			n, ok := claim.N()
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, n)
		})
	}
}

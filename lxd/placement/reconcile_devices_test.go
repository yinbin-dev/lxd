package placement

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/features"
)

func TestReconcileClaimsDeviceNearKeptCPUs(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		// NUMA nodes 0 and 1 each have 4 dedicated CPUs and one free GPU.
		id, err := tx.CreateNode("member01", "192.0.2.1")
		require.NoError(t, err)

		gpus := make([]dbCluster.InventoryRow, 0, 2)
		cpus := make([]dbCluster.CPURow, 0, 8)
		shared := make([]dbCluster.InventoryRow, 0, 2)
		for node := range int64(2) {
			gpus = append(gpus, dbCluster.InventoryRow{
				ResourceType: dbCluster.ResourceTypeGPUPhysical,
				GroupKey:     fmt.Sprintf("10de:2331@numa%d", node),
				NUMANode:     node,
				Capacity:     1,
			})

			shared = append(shared, dbCluster.InventoryRow{
				ResourceType: dbCluster.ResourceTypeCPUShared,
				GroupKey:     fmt.Sprintf("numa%d", node),
				NUMANode:     node,
				Overcommit:   100,
			})

			for cpu := node * 4; cpu < node*4+4; cpu++ {
				cpus = append(cpus, dbCluster.CPURow{CPU: cpu, Core: cpu - cpu%2, CacheDomain: node * 4, NUMANode: node, Pool: dbCluster.ResourceTypeCPUDedicated})
			}
		}

		require.NoError(t, dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, gpus))
		require.NoError(t, dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, shared))
		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, ?, 'c1', 2, 0, 1, '')`, id)
		require.NoError(t, err)

		member := db.NodeInfo{ID: id, Name: "member01", Address: "192.0.2.1", Config: map[string]string{"resources.cpu.dedicated.reserve": "0"}}

		// The instance holds 4 dedicated CPUs on node 1.
		target := ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4, RequestedNUMANodes: []int64{1}}}
		_, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)

		// A GPU added to the config gets the GPU of node 1 at the next start, and the CPUs stay.
		gpu := models.DeviceRequirement{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 4}
		_, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)

		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), id, 1)
		require.NoError(t, err)
		assert.Equal(t, map[int64]int64{1: 4}, claim.DedicatedOnNode)
		require.Contains(t, claim.Devices, "gpu0")
		assert.Equal(t, int64(1), claim.Devices["gpu0"].NUMANode)
		return nil
	})
	require.NoError(t, err)
}

func TestReconcileClaimsPreferredGPUGroup(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	gpu0 := models.DeviceRequirement{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1}
	gpu1 := gpu0
	gpu1.Device = "gpu1"

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		// The member has one GPU, and the instance holds it for its preferred gpu0. The GPU reserve is 0.
		require.NoError(t, tx.UpdateClusterConfig(map[string]string{"instances.placement.gpu.reserve": "0"}))
		member := seedClaimMember(t, tx, ctx)
		target := ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu0}}}
		_, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)

		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		require.Contains(t, claim.Devices, "gpu0")

		// A second preferred GPU makes the group of two GPUs, which the member cannot supply. The two get no unit.
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu0, gpu1}}
		changes, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "true", "volatile.gpu1.unmet": "true"}, changes)

		claim, err = dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.Empty(t, claim.Devices)
		return nil
	})
	require.NoError(t, err)
}

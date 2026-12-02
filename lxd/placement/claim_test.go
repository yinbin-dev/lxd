package placement

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/features"
)

// seedClaimMember creates a member with one GPU on node 0 and 4 dedicated cores (8 CPUs) on node 0, and two instance
// rows on it.
func seedClaimMember(t *testing.T, tx *db.ClusterTx, ctx context.Context) db.NodeInfo {
	t.Helper()

	id, err := tx.CreateNode("member01", "192.0.2.1")
	require.NoError(t, err)

	err = dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa0", Capacity: 1, Attributes: `{"vendor":"10de","product":"2331"}`,
	}})
	require.NoError(t, err)

	cpus := make([]dbCluster.CPURow, 0, 8)
	for cpu := range int64(8) {
		cpus = append(cpus, dbCluster.CPURow{CPU: cpu, Core: cpu - cpu%2, Pool: dbCluster.ResourceTypeCPUDedicated})
	}

	err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, []dbCluster.InventoryRow{
		{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 0, Overcommit: 100},
	})
	require.NoError(t, err)

	for i := range 2 {
		_, err = tx.Tx().ExecContext(ctx, fmt.Sprintf(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (%d, %d, 'c%d', 2, 0, 1, '')`, i+1, id, i+1))
		require.NoError(t, err)
	}

	return db.NodeInfo{ID: id, Name: "member01", Address: "192.0.2.1"}
}

func TestPlaceInstanceAndWriteClaim(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	requirement := &CapabilityRequirement{
		Devices:  []models.DeviceRequirement{{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}},
		CPUPool:  CPUPoolDedicated,
		CPUCount: 4,
	}

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedClaimMember(t, tx, ctx)

		selected, err := PlaceInstance(ctx, tx, Request{Candidates: []db.NodeInfo{member}, Capability: requirement})
		require.NoError(t, err)
		require.Equal(t, member.ID, selected.ID)

		plan, err := PlanClaim(ctx, tx, member, Request{Capability: requirement})
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.Len(t, plan.DedicatedCPUs, 4)
		require.NoError(t, WriteClaim(ctx, tx, plan, 1))

		// The GPU is taken. A second instance with the same requirement finds no eligible member.
		_, err = PlaceInstance(ctx, tx, Request{Candidates: []db.NodeInfo{member}, Capability: requirement})
		require.ErrorIs(t, err, ErrNoEligibleCandidate)

		// The same plan again fails its guarded writes.
		require.Error(t, WriteClaim(ctx, tx, plan, 2))

		// After the release, the member can supply the requirement again.
		require.NoError(t, dbCluster.ReleaseInstanceClaims(ctx, tx.Tx(), 1))
		plan, err = PlanClaim(ctx, tx, member, Request{Capability: requirement})
		require.NoError(t, err)
		require.NotNil(t, plan)
		return nil
	})
	require.NoError(t, err)
}

func TestPlanClaimWithoutCapabilityReturnsNoPlan(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedClaimMember(t, tx, ctx)

		plan, err := PlanClaim(ctx, tx, member, Request{})
		require.NoError(t, err)
		assert.Nil(t, plan)
		return nil
	})
	require.NoError(t, err)
}

func TestWriteClaimNilPlan(t *testing.T) {
	require.NoError(t, WriteClaim(context.Background(), nil, nil, 1))
}

func TestRecordLocalityMetrics(t *testing.T) {
	n := int64(0)
	plan := &ClaimPlan{
		CPUCount:     4,
		AllowedNodes: []int64{0, 1},
		N:            &n,
		CPUNode:      map[int64]int64{},
		Units: []models.PlannedUnit{
			{ResourceType: dbCluster.ResourceTypeGPUPhysical, NUMANode: 0, Quantity: 1, Device: "gpu0"},
			{ResourceType: dbCluster.ResourceTypeNICAccel, NUMANode: 1, Quantity: 1, Device: "eth0"},
			{ResourceType: dbCluster.ResourceTypeCPUShared, NUMANode: 0, Quantity: 4},
		},
	}

	before := counterValue(metrics.PlacementCapabilityUnpinnedTotal, map[string]string{"resource_type": "nic_accel", "alignment": "none", "reason": "other_accelerator"})
	recordLocalityMetrics(plan)
	after := counterValue(metrics.PlacementCapabilityUnpinnedTotal, map[string]string{"resource_type": "nic_accel", "alignment": "none", "reason": "other_accelerator"})

	// The GPU node holds the 4 CPUs. The NIC on node 1 is not local, because the GPU got the node.
	assert.Equal(t, before+1, after)
	assert.Equal(t, 0.0, counterValue(metrics.PlacementCapabilityUnpinnedTotal, map[string]string{"resource_type": "gpu_physical", "alignment": "none", "reason": "capacity"}))
}

// counterValue returns the value of the sample of metric with labels, or 0.
func counterValue(metric metrics.MetricType, labels map[string]string) float64 {
	for _, sample := range metrics.CapabilitySamples()[metric] {
		if maps.Equal(sample.Labels, labels) {
			return sample.Value
		}
	}

	return 0
}

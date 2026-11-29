package placement

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/features"
)

func TestReconcileClaims(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	gpu := models.DeviceRequirement{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedClaimMember(t, tx, ctx)
		claim := func() dbCluster.InstanceClaim {
			c, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
			require.NoError(t, err)
			return c
		}

		target := ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 4}}

		// A new claim.
		_, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Len(t, claim().DedicatedCPUs, 4)
		assert.Contains(t, claim().Devices, "gpu0")
		first := claim().DedicatedCPUs

		// The same config again keeps each unit.
		_, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Equal(t, first, claim().DedicatedCPUs)

		// A larger count keeps the held CPUs and adds CPUs.
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 6}
		_, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Len(t, claim().DedicatedCPUs, 6)
		assert.Subset(t, claim().DedicatedCPUs, first)

		// A running VM cannot move to a different pool.
		target.RunningVM = true
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolShared, CPUCount: 2}
		_, err = ReconcileClaims(ctx, tx, target)
		require.ErrorIs(t, err, ErrRunningVMPoolChange)

		// The GPU goes away. Its unit goes with it, and the CPUs stay.
		target.RunningVM = false
		target.Requirement = &CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}
		_, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.NotContains(t, claim().Devices, "gpu0")
		assert.Len(t, claim().DedicatedCPUs, 6)

		// Instance 2 takes the GPU. A required GPU for instance 1 then fails, and its claims do not change.
		other := ReconcileTarget{Member: member, InstanceID: 2, Requirement: &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}}}
		_, err = ReconcileClaims(ctx, tx, other)
		require.NoError(t, err)

		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 6}
		_, err = ReconcileClaims(ctx, tx, target)
		require.ErrorIs(t, err, ErrNoEligibleCandidate)

		// A preferred GPU without a unit gets volatile.gpu0.unmet.
		preferred := gpu
		preferred.Required = false
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{preferred}, CPUPool: CPUPoolDedicated, CPUCount: 6}
		changes, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "true"}, changes)
		return nil
	})
	require.NoError(t, err)
}

func TestReconcileClaimsDeviceSelector(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	gpu := models.DeviceRequirement{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedClaimMember(t, tx, ctx)
		target := ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}}}
		_, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)

		// The held GPU has product 2331, so a productid of 2331 keeps the unit.
		same := gpu
		same.ProductID = "2331"
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{same}}
		changes, err := ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Empty(t, changes)

		// A productid that the held GPU does not have releases the unit. The preferred device then has no unit.
		other := gpu
		other.ProductID = "ffff"
		other.Required = false
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{other}}
		changes, err = ReconcileClaims(ctx, tx, target)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "true"}, changes)

		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.NotContains(t, claim.Devices, "gpu0")
		return nil
	})
	require.NoError(t, err)
}

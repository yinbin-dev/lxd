package placement

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/instance/instancetype"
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
		target.Type = instancetype.VM
		target.Intent = IntentRunningUpdate
		target.Requirement = &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolShared, CPUCount: 2}
		_, err = ReconcileClaims(ctx, tx, target)
		require.ErrorIs(t, err, ErrRunningVMPoolChange)

		// The GPU goes away. Its unit goes with it, and the CPUs stay.
		target.Intent = IntentStart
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

func TestReconcileClaimsRunningVMPreferDedicated(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	// 4 dedicated CPUs and 8 shared CPUs on node 0, with no dedicated reserve.
	var member db.NodeInfo
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		id, err := tx.CreateNode("member01", "192.0.2.1")
		require.NoError(t, err)

		cpus := make([]dbCluster.CPURow, 0, 12)
		for cpu := range int64(12) {
			pool := dbCluster.ResourceTypeCPUShared
			if cpu < 4 {
				pool = dbCluster.ResourceTypeCPUDedicated
			}

			cpus = append(cpus, dbCluster.CPURow{CPU: cpu, Core: cpu - cpu%2, Pool: pool})
		}

		err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, []dbCluster.InventoryRow{
			{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa0", Capacity: 8, Overcommit: 100},
		})
		require.NoError(t, err)

		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, ?, 'v1', 2, 1, 1, '')`, id)
		require.NoError(t, err)

		member = db.NodeInfo{ID: id, Name: "member01", Address: "192.0.2.1", Config: map[string]string{"resources.cpu.dedicated.reserve": "0"}}
		_, err = ReconcileClaims(ctx, tx, ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 2}})
		return err
	})
	require.NoError(t, err)

	reconcile := func(runningVM bool) (dbCluster.InstanceClaim, error) {
		var claim dbCluster.InstanceClaim
		err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
			target := ReconcileTarget{Member: member, InstanceID: 1, Type: instancetype.VM, Requirement: &CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 6}}
			if runningVM {
				target.Intent = IntentRunningUpdate
			}

			_, err := ReconcileClaims(ctx, tx, target)
			if err != nil {
				return err
			}

			claim, err = dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
			return err
		})

		return claim, err
	}

	// A running VM that grows past the free dedicated CPUs cannot move to shared, and its claim does not change.
	_, err = reconcile(true)
	require.ErrorIs(t, err, ErrRunningVMPoolChange)

	err = testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.Len(t, claim.DedicatedCPUs, 2)
		return nil
	})
	require.NoError(t, err)

	// A stopped VM moves to shared.
	claim, err := reconcile(false)
	require.NoError(t, err)
	assert.Empty(t, claim.DedicatedCPUs)
	assert.Equal(t, []dbCluster.NodeCount{{NUMANode: 0, Count: 6}}, claim.SharedCPUs)
}

func TestReconcileClaimsScaleUpNodes(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	// Node 0 has dedicated CPUs 0-7, and node 1 has dedicated CPUs 8-23. The dedicated reserve is 0.
	var member db.NodeInfo
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		id, err := tx.CreateNode("member01", "192.0.2.1")
		require.NoError(t, err)

		cpus := make([]dbCluster.CPURow, 0, 24)
		for cpu := range int64(24) {
			node := int64(0)
			if cpu >= 8 {
				node = 1
			}

			cpus = append(cpus, dbCluster.CPURow{CPU: cpu, Core: cpu - cpu%2, CacheDomain: node * 8, NUMANode: node, Pool: dbCluster.ResourceTypeCPUDedicated})
		}

		err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, []dbCluster.InventoryRow{
			{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa0", NUMANode: 0, Capacity: 0, Overcommit: 100},
			{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa1", NUMANode: 1, Capacity: 0, Overcommit: 100},
		})
		require.NoError(t, err)

		for i := range 2 {
			_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (?, ?, ?, 2, 0, 1, '')`, i+1, id, fmt.Sprintf("c%d", i+1))
			require.NoError(t, err)
		}

		member = db.NodeInfo{ID: id, Name: "member01", Address: "192.0.2.1", Config: map[string]string{"resources.cpu.dedicated.reserve": "0"}}

		// Instance 1 holds 4 CPUs on node 0, and instance 2 holds CPUs 4 and 5.
		_, err = ReconcileClaims(ctx, tx, ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4}})
		require.NoError(t, err)
		_, err = ReconcileClaims(ctx, tx, ReconcileTarget{Member: member, InstanceID: 2, Requirement: &CapabilityRequirement{CPUSet: []int64{4, 5}}})
		return err
	})
	require.NoError(t, err)

	resize := func(count int64, running bool) (dbCluster.InstanceClaim, error) {
		var claim dbCluster.InstanceClaim
		err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
			target := ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: count}}
			if running {
				target.Intent = IntentRunningUpdate
			}

			_, err := ReconcileClaims(ctx, tx, target)
			if err != nil {
				return err
			}

			claim, err = dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
			return err
		})

		return claim, err
	}

	// An increase to 6 stays on node 0.
	claim, err := resize(6, true)
	require.NoError(t, err)
	assert.Equal(t, []int64{0, 1, 2, 3, 6, 7}, claim.DedicatedCPUs)

	// An increase to 8 needs node 1, which can hold 8 CPUs. The change fails, and the claim does not change.
	_, err = resize(8, true)
	require.ErrorIs(t, err, ErrCPUsOnNewNUMANode)

	err = testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.Equal(t, []int64{0, 1, 2, 3, 6, 7}, claim.DedicatedCPUs)
		return nil
	})
	require.NoError(t, err)

	// The same increase at a start succeeds, because the instance does not run. It keeps the CPUs on node 0.
	claim, err = resize(8, false)
	require.NoError(t, err)
	assert.Len(t, claim.DedicatedCPUs, 8)
	assert.Subset(t, claim.DedicatedCPUs, []int64{0, 1, 2, 3, 6, 7})

	// An increase to 18 is more than node 1 can hold. The claim keeps its CPUs and spans the two nodes.
	claim, err = resize(18, true)
	require.NoError(t, err)
	assert.Len(t, claim.DedicatedCPUs, 18)
	assert.Subset(t, claim.DedicatedCPUs, []int64{0, 1, 2, 3, 6, 7})
}

// seedClaimOnlyMember adds a member with 6 dedicated CPUs, 2 shared CPUs, and one GPU on NUMA node 0, and the
// instances 1 and 2 on it.
func seedClaimOnlyMember(t *testing.T, tx *db.ClusterTx, ctx context.Context) db.NodeInfo {
	t.Helper()

	id, err := tx.CreateNode("member01", "192.0.2.1")
	require.NoError(t, err)

	err = dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		GroupKey:     "10de:2331@numa0",
		Capacity:     1,
		Attributes:   `{"vendor":"10de","product":"2331"}`,
	}})
	require.NoError(t, err)

	cpus := make([]dbCluster.CPURow, 0, 8)
	for cpu := range int64(8) {
		pool := dbCluster.ResourceTypeCPUDedicated
		if cpu >= 6 {
			pool = dbCluster.ResourceTypeCPUShared
		}

		cpus = append(cpus, dbCluster.CPURow{
			CPU:  cpu,
			Core: cpu - cpu%2,
			Pool: pool,
		})
	}

	err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeCPUShared,
		GroupKey:     "numa0",
		Capacity:     2,
		Overcommit:   100,
	}})
	require.NoError(t, err)

	for i := range 2 {
		_, err = tx.Tx().ExecContext(ctx, fmt.Sprintf(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (%d, %d, 'c%d', 2, 0, 1, '')`, i+1, id, i+1))
		require.NoError(t, err)
	}

	return db.NodeInfo{
		ID:      id,
		Name:    "member01",
		Address: "192.0.2.1",
	}
}

func TestReconcileClaimsClaimOnly(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	gpu := models.DeviceRequirement{
		Device:       "gpu0",
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		MIGGI:        -1,
		MIGCI:        -1,
		Required:     true,
	}

	type step struct {
		requirement CapabilityRequirement
		claimOnly   bool
	}

	tests := []struct {
		name  string
		steps []step
		check func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim)
	}{
		{
			name: "An increase claims the added CPUs, and the release finds nothing to drop",
			steps: []step{
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4}, claimOnly: true},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4}},
			},
			check: func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Len(t, afterClaimOnly.DedicatedCPUs, 4)
				assert.Subset(t, afterClaimOnly.DedicatedCPUs, before.DedicatedCPUs)
				assert.ElementsMatch(t, afterClaimOnly.DedicatedCPUs, after.DedicatedCPUs)
			},
		},
		{
			name: "A decrease keeps all CPUs, and the release drops the difference",
			steps: []step{
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4}},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 1}, claimOnly: true},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 1}},
			},
			check: func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.ElementsMatch(t, before.DedicatedCPUs, afterClaimOnly.DedicatedCPUs)
				assert.Len(t, after.DedicatedCPUs, 1)
				assert.Subset(t, before.DedicatedCPUs, after.DedicatedCPUs)
			},
		},
		{
			name: "A move from shared to dedicated holds the two pools, and the release keeps the dedicated CPUs",
			steps: []step{
				{requirement: CapabilityRequirement{CPUPool: CPUPoolShared, CPUCount: 2}},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}, claimOnly: true},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}},
			},
			check: func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Equal(t, before.SharedCPUs, afterClaimOnly.SharedCPUs)
				assert.Len(t, afterClaimOnly.DedicatedCPUs, 2)
				assert.Empty(t, after.SharedCPUs)
				assert.ElementsMatch(t, afterClaimOnly.DedicatedCPUs, after.DedicatedCPUs)
			},
		},
		{
			name: "A removed device keeps its unit, and the release drops it",
			steps: []step{
				{requirement: CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 2}},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}, claimOnly: true},
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}},
			},
			check: func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Contains(t, afterClaimOnly.Devices, "gpu0")
				assert.ElementsMatch(t, before.DedicatedCPUs, afterClaimOnly.DedicatedCPUs)
				assert.NotContains(t, after.Devices, "gpu0")
			},
		},
		{
			name: "A config without CPUs keeps the CPUs until the release",
			steps: []step{
				{requirement: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}},
				{requirement: CapabilityRequirement{}, claimOnly: true},
				{requirement: CapabilityRequirement{}},
			},
			check: func(t *testing.T, before dbCluster.InstanceClaim, afterClaimOnly dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.ElementsMatch(t, before.DedicatedCPUs, afterClaimOnly.DedicatedCPUs)
				assert.Empty(t, after.DedicatedCPUs)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			testCluster, cleanup := db.NewTestCluster(t)
			defer cleanup()

			err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				member := seedClaimOnlyMember(t, tx, ctx)
				claims := make([]dbCluster.InstanceClaim, 0, len(test.steps))
				for _, s := range test.steps {
					requirement := s.requirement
					intent := IntentRunningUpdate
					if s.claimOnly {
						intent = IntentProfileChange
					}

					_, err := ReconcileClaims(ctx, tx, ReconcileTarget{
						Member:      member,
						InstanceID:  1,
						Requirement: &requirement,
						Intent:      intent,
					})
					require.NoError(t, err)

					claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
					require.NoError(t, err)
					claims = append(claims, claim)
				}

				test.check(t, claims[0], claims[1], claims[2])
				return nil
			})
			require.NoError(t, err)
		})
	}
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

func TestReconcileClaimsStoppedUpdate(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	gpu := models.DeviceRequirement{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}
	gpu1 := gpu
	gpu1.Device = "gpu1"

	tests := []struct {
		name  string
		want  CapabilityRequirement
		check func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim)
	}{
		{
			name: "A removed GPU releases its unit, and the CPUs stay",
			want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4},
			check: func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Empty(t, after.Devices)
				assert.Equal(t, before.DedicatedCPUs, after.DedicatedCPUs)
			},
		},
		{
			name: "A larger count keeps the held CPUs, and the start adds the difference",
			want: CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 6},
			check: func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Equal(t, before.DedicatedCPUs, after.DedicatedCPUs)
				assert.Contains(t, after.Devices, "gpu0")
			},
		},
		{
			name: "A smaller count keeps a part of the held CPUs",
			want: CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 2},
			check: func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Len(t, after.DedicatedCPUs, 2)
				assert.Subset(t, before.DedicatedCPUs, after.DedicatedCPUs)
			},
		},
		{
			name: "A different pool releases the CPUs",
			want: CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolShared, CPUCount: 4},
			check: func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Empty(t, after.DedicatedCPUs)
				assert.Empty(t, after.SharedCPUs)
				assert.Contains(t, after.Devices, "gpu0")
			},
		},
		{
			name: "A new device gets no unit",
			want: CapabilityRequirement{Devices: []models.DeviceRequirement{gpu, gpu1}, CPUPool: CPUPoolDedicated, CPUCount: 4},
			check: func(t *testing.T, before dbCluster.InstanceClaim, after dbCluster.InstanceClaim) {
				assert.Equal(t, before, after)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			testCluster, cleanup := db.NewTestCluster(t)
			defer cleanup()

			err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				member := seedClaimMember(t, tx, ctx)
				claim := func() dbCluster.InstanceClaim {
					c, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
					require.NoError(t, err)
					return c
				}

				_, err := ReconcileClaims(ctx, tx, ReconcileTarget{Member: member, InstanceID: 1, Requirement: &CapabilityRequirement{Devices: []models.DeviceRequirement{gpu}, CPUPool: CPUPoolDedicated, CPUCount: 4}})
				require.NoError(t, err)
				before := claim()

				want := test.want
				_, err = ReconcileClaims(ctx, tx, ReconcileTarget{Member: member, InstanceID: 1, Requirement: &want, Intent: IntentStoppedUpdate})
				require.NoError(t, err)
				test.check(t, before, claim())
				return nil
			})
			require.NoError(t, err)
		})
	}
}

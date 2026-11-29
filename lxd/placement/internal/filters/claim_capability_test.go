package filters

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

// preferredGPU returns a preferred gpu_physical device requirement.
func preferredGPU(name string) models.DeviceRequirement {
	return models.DeviceRequirement{Device: name, ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1}
}

// preferredNIC returns a preferred accelerated nic device requirement.
func preferredNIC(name string) models.DeviceRequirement {
	return models.DeviceRequirement{Device: name, ResourceType: dbCluster.ResourceTypeNICAccel, MIGGI: -1, MIGCI: -1}
}

// claim runs ClaimCapability on members in one tier, or in tiers when tiers is set, and returns the plan.
func claim(t *testing.T, members []testMember, requirement models.CapabilityRequirement, gpuReserve int64, tiers func(models.Candidates) models.Candidates) *models.ClaimPlan {
	t.Helper()

	cluster, infos := seedMembers(t, members)
	var plan *models.ClaimPlan
	err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		args := &models.PlacementArgs{
			Capability: &requirement,
			Reserves:   map[dbCluster.DeviceFamily]int64{dbCluster.DeviceFamilyGPU: gpuReserve},
		}

		candidates := models.NewCandidates(infos)
		if tiers != nil {
			candidates = tiers(candidates)
		}

		_, err := ClaimCapability(ctx, tx, args, candidates)
		require.NoError(t, err)
		plan = args.ClaimPlan
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, plan)
	return plan
}

func TestClaimCapabilityPoolRanksAbovePreferredGPU(t *testing.T) {
	members := []testMember{
		{name: "gpu-shared", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{16}},
		{name: "dedicated", dedicated: []int{8}, shared: []int{4}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 4, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, "dedicated", plan.Member.Name)
	assert.Equal(t, models.CPUPoolDedicated, plan.Rung.Pool)
	assert.Equal(t, "rank", plan.Unmet["gpu0"].Reason)
	assert.Len(t, plan.DedicatedCPUs, 4)
}

func TestClaimCapabilityOneNodeRanksAbovePreferredGPU(t *testing.T) {
	// The GPU is on node 0, which has 2 free dedicated cores. Node 1 holds the claim without the GPU.
	members := []testMember{
		{name: "m1", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{2, 8}, shared: []int{0, 0}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolDedicated, CPUCount: 8, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
	plan := claim(t, members, requirement, 0, nil)

	assert.True(t, plan.Rung.FitsOnOneNode)
	assert.False(t, plan.Rung.GPUs)
	for _, cpu := range plan.DedicatedCPUs {
		assert.GreaterOrEqual(t, cpu, int64(4), "CPU %d is not on node 1", cpu)
	}
}

func TestClaimCapabilityRequiredGPUNodeSupplyRanks(t *testing.T) {
	// Neither member can hold 20 dedicated CPUs on one node. The GPU node of "more" supplies more of them.
	members := []testMember{
		{name: "fewer", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{2, 8}, shared: []int{0, 0}},
		{name: "more", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{5, 8}, shared: []int{0, 0}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolDedicated, CPUCount: 20, Devices: []models.DeviceRequirement{requiredGPU("gpu0")}}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, "more", plan.Member.Name)
	require.NotNil(t, plan.N)
	assert.Equal(t, int64(0), *plan.N)
	assert.Equal(t, int64(10), plan.GPUNodeCPUs)
}

func TestClaimCapabilityNICRanksAboveGPU(t *testing.T) {
	members := []testMember{
		{name: "gpu-only", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
		{name: "nic-only", devices: []dbCluster.InventoryRow{nicVFs(0, 4)}, dedicated: []int{0}, shared: []int{8}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2, Devices: []models.DeviceRequirement{preferredGPU("gpu0"), preferredNIC("eth0")}}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, "nic-only", plan.Member.Name)
	assert.Equal(t, 1, plan.Rung.NICs)
	assert.False(t, plan.Rung.GPUs)
}

func TestClaimCapabilityRequiredDevicesShareUnits(t *testing.T) {
	// The device without a selector must leave the 1002 GPU to the device that asks for vendor 1002.
	members := []testMember{{name: "m1", devices: []dbCluster.InventoryRow{vendorGPU("1002", "73bf"), vendorGPU("10de", "2331")}}}

	vendor := requiredGPU("gpu1")
	vendor.VendorID = "1002"
	plan := claim(t, members, models.CapabilityRequirement{Devices: []models.DeviceRequirement{requiredGPU("gpu0"), vendor}}, 0, nil)

	units := map[string]int64{}
	for _, unit := range plan.Units {
		units[unit.Device] = unit.InventoryID
	}

	require.Len(t, units, 2)
	assert.NotEqual(t, units["gpu0"], units["gpu1"])

	// The same devices with the names reversed.
	vendor.Device = "gpu0"
	plan = claim(t, members, models.CapabilityRequirement{Devices: []models.DeviceRequirement{vendor, requiredGPU("gpu1")}}, 0, nil)
	assert.Len(t, plan.Units, 2)
}

func TestClaimCapabilityPreferredGPUsAreOneGroup(t *testing.T) {
	members := []testMember{
		{name: "one", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
		{name: "two", devices: []dbCluster.InventoryRow{physicalGPUs(0, 2)}, dedicated: []int{0}, shared: []int{8}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2, Devices: []models.DeviceRequirement{preferredGPU("gpu0"), preferredGPU("gpu1")}}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, "two", plan.Member.Name)
	assert.True(t, plan.Rung.GPUs)

	devices := 0
	for _, unit := range plan.Units {
		if unit.Device != "" {
			devices++
		}
	}

	assert.Equal(t, 2, devices)
}

func TestClaimCapabilityAvoidsFreeGPUsWithoutGPU(t *testing.T) {
	members := []testMember{
		{name: "gpu", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
		{name: "plain", dedicated: []int{0}, shared: []int{8}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, "plain", plan.Member.Name)
}

func TestClaimCapabilityKeepsTiers(t *testing.T) {
	members := []testMember{
		{name: "preferred", dedicated: []int{0}, shared: []int{8}},
		{name: "has-gpu", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
	plan := claim(t, members, requirement, 0, func(c models.Candidates) models.Candidates {
		return c.Prefer(func(m db.NodeInfo) bool { return m.Name == "preferred" })
	})

	assert.Equal(t, "preferred", plan.Member.Name)
	assert.Equal(t, "rank", plan.Unmet["gpu0"].Reason)
}

func TestClaimCapabilityClusterReserve(t *testing.T) {
	// The cluster has 2 GPUs of one model. With a reserve of 100%, a preferred GPU gets none.
	members := []testMember{
		{name: "m1", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
		{name: "m2", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}},
	}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
	plan := claim(t, members, requirement, 100, nil)
	assert.Equal(t, "reserve", plan.Unmet["gpu0"].Reason)

	// With 50%, the cluster keeps 1 of 2 free GPUs: the preferred GPU gets the other.
	plan = claim(t, members, requirement, 50, nil)
	assert.Empty(t, plan.Unmet)
	assert.True(t, plan.Rung.GPUs)
}

func TestClaimCapabilityReserveCountsCandidates(t *testing.T) {
	// The only candidate is an evacuated member with a free GPU, as in a claim on the member of an instance. The
	// candidate counts in the cluster reserve, so the preferred GPU gets its unit.
	members := []testMember{{name: "m1", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{0}, shared: []int{8}}}
	cluster, infos := seedMembers(t, members)

	err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		err := tx.UpdateNodeStatus(infos[0].ID, db.ClusterMemberStateEvacuated)
		require.NoError(t, err)

		requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 2, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
		args := &models.PlacementArgs{
			Capability: &requirement,
			Reserves:   map[dbCluster.DeviceFamily]int64{dbCluster.DeviceFamilyGPU: 0},
		}

		_, err = ClaimCapability(ctx, tx, args, models.NewCandidates(infos))
		require.NoError(t, err)
		require.NotNil(t, args.ClaimPlan)
		assert.Empty(t, args.ClaimPlan.Unmet)
		assert.True(t, args.ClaimPlan.Rung.GPUs)
		return nil
	})
	require.NoError(t, err)
}

func TestClaimCapabilitySharedFillsNodes(t *testing.T) {
	// Node 0 has 3 shared CPUs at 150%, a limit of 4, and node 1 has 2, a limit of 3. Without an accelerator, the
	// node with the least load comes first, and a tie goes to the lower node. A claim of 7 takes 4 and 3.
	members := []testMember{{name: "m1", dedicated: []int{0, 0}, shared: []int{3, 2}, overcommit: 150}}

	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 7}
	plan := claim(t, members, requirement, 0, nil)

	assert.False(t, plan.Rung.FitsOnOneNode)
	quantities := map[int64]int64{}
	for _, unit := range plan.Units {
		quantities[unit.NUMANode] += unit.Quantity
	}

	assert.Equal(t, map[int64]int64{0: 4, 1: 3}, quantities)
}

func TestClaimCapabilityNamedCPUs(t *testing.T) {
	// CPUs 0 and 1 are one dedicated core on node 0. CPU 4 is shared on node 0.
	members := []testMember{{name: "m1", dedicated: []int{2}, shared: []int{2}}}

	requirement := models.CapabilityRequirement{CPUSet: []int64{0, 1, 4}}
	plan := claim(t, members, requirement, 0, nil)

	assert.Equal(t, []int64{0, 1}, plan.DedicatedCPUs)
	require.Len(t, plan.Units, 1)
	assert.Equal(t, int64(1), plan.Units[0].Quantity)
}

func TestClaimRungs(t *testing.T) {
	requirement := models.CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 4, Devices: []models.DeviceRequirement{preferredGPU("gpu0")}}
	rungs := claimRungs(requirement)
	require.Len(t, rungs, 8)
	assert.Equal(t, models.ClaimRung{Pool: models.CPUPoolDedicated, FitsOnOneNode: true, GPUs: true}, rungs[0])
	assert.Equal(t, models.ClaimRung{Pool: models.CPUPoolDedicated, FitsOnOneNode: true, GPUs: false}, rungs[1])
	assert.Equal(t, models.ClaimRung{Pool: models.CPUPoolShared, FitsOnOneNode: false, GPUs: false}, rungs[7])
}

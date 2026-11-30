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

// requiredGPU returns a required gpu_physical device requirement.
func requiredGPU(name string) models.DeviceRequirement {
	return models.DeviceRequirement{Device: name, ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, Required: true}
}

func TestFilterByCapabilities(t *testing.T) {
	members := []testMember{
		{name: "one-gpu", devices: []dbCluster.InventoryRow{physicalGPUs(0, 1)}, dedicated: []int{2, 2}, shared: []int{4, 4}},
		{name: "two-gpus", devices: []dbCluster.InventoryRow{physicalGPUs(1, 2)}, dedicated: []int{4, 4}, shared: []int{4, 4}},
		{name: "no-gpu", dedicated: []int{8, 8}, shared: []int{8, 8}},
		{name: "unclassified"},
	}

	cluster, infos := seedMembers(t, members)

	tests := []struct {
		name        string
		requirement models.CapabilityRequirement
		want        []string
		wantErr     bool
	}{
		{
			name:        "one required GPU",
			requirement: models.CapabilityRequirement{Devices: []models.DeviceRequirement{requiredGPU("gpu0")}},
			want:        []string{"one-gpu", "two-gpus"},
		},
		{
			name:        "two required GPUs of one model need two free units",
			requirement: models.CapabilityRequirement{Devices: []models.DeviceRequirement{requiredGPU("gpu0"), requiredGPU("gpu1")}},
			want:        []string{"two-gpus"},
		},
		{
			name: "a preferred GPU removes no member",
			requirement: models.CapabilityRequirement{Devices: []models.DeviceRequirement{
				{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1},
			}},
			want: []string{"one-gpu", "two-gpus", "no-gpu", "unclassified"},
		},
		{
			name:        "dedicated CPUs add the allowed nodes together",
			requirement: models.CapabilityRequirement{CPUPool: models.CPUPoolDedicated, CPUCount: 12},
			want:        []string{"two-gpus", "no-gpu"},
		},
		{
			name:        "limits.cpu.nodes limits the nodes",
			requirement: models.CapabilityRequirement{CPUPool: models.CPUPoolDedicated, CPUCount: 12, RequestedNUMANodes: []int64{0}},
			want:        []string{"no-gpu"},
		},
		{
			name:        "shared headroom, and no member without a classification",
			requirement: models.CapabilityRequirement{CPUPool: models.CPUPoolShared, CPUCount: 8},
			want:        []string{"one-gpu", "two-gpus", "no-gpu"},
		},
		{
			name:        "prefer_dedicated falls back to shared headroom",
			requirement: models.CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 8},
			want:        []string{"one-gpu", "two-gpus", "no-gpu"},
		},
		{
			name:        "a named cpuset needs free dedicated CPUs or shared headroom",
			requirement: models.CapabilityRequirement{CPUSet: []int64{0, 1}},
			want:        []string{"one-gpu", "two-gpus", "no-gpu"},
		},
		{
			name:        "no member has the capacity",
			requirement: models.CapabilityRequirement{CPUPool: models.CPUPoolDedicated, CPUCount: 64},
			wantErr:     true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				args := &models.PlacementArgs{Capability: &test.requirement}
				got, err := FilterByCapabilities(ctx, tx, args, models.NewCandidates(infos))
				if test.wantErr {
					var noCandidates *NoCandidatesError
					require.ErrorAs(t, err, &noCandidates)
					return nil
				}

				require.NoError(t, err)
				assert.Equal(t, test.want, names(got.All()))
				return nil
			})
			require.NoError(t, err)
		})
	}
}

// vendorGPU returns a gpu_physical inventory row with one GPU of vendor and product on node 0.
func vendorGPU(vendor string, product string) dbCluster.InventoryRow {
	return dbCluster.InventoryRow{
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		GroupKey:     vendor + ":" + product + "@numa0",
		Capacity:     1,
		Attributes:   `{"vendor":"` + vendor + `","product":"` + product + `"}`,
	}
}

func TestFilterByCapabilitiesOverlappingSelectors(t *testing.T) {
	// Each selector alone matches a free GPU, but the two devices match only the 1002:73bf GPU.
	members := []testMember{{name: "m1", devices: []dbCluster.InventoryRow{vendorGPU("1002", "73bf"), vendorGPU("10de", "2331")}}}
	cluster, infos := seedMembers(t, members)

	vendor := requiredGPU("gpu0")
	vendor.VendorID = "1002"
	product := requiredGPU("gpu1")
	product.VendorID = "1002"
	product.ProductID = "73bf"

	err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		args := &models.PlacementArgs{Capability: &models.CapabilityRequirement{Devices: []models.DeviceRequirement{vendor, product}}}
		_, err := FilterByCapabilities(ctx, tx, args, models.NewCandidates(infos))
		var noCandidates *NoCandidatesError
		require.ErrorAs(t, err, &noCandidates)
		assert.Contains(t, noCandidates.Reason, "combination")

		// A device without a selector takes the other GPU.
		args = &models.PlacementArgs{Capability: &models.CapabilityRequirement{Devices: []models.DeviceRequirement{requiredGPU("gpu0"), product}}}
		got, err := FilterByCapabilities(ctx, tx, args, models.NewCandidates(infos))
		require.NoError(t, err)
		assert.Equal(t, []string{"m1"}, names(got.All()))
		return nil
	})
	require.NoError(t, err)
}

func TestFilterByCapabilitiesDedicatedReserve(t *testing.T) {
	// 16 dedicated CPUs, all free. With the default 50% reserve, prefer_dedicated can take 8, and not 9.
	members := []testMember{{name: "m1", dedicated: []int{8}, shared: []int{0}}}
	cluster, infos := seedMembers(t, members)

	err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		capacity, err := dbCluster.GetMemberCapacity(ctx, tx.Tx(), infos[0].ID)
		require.NoError(t, err)

		assert.True(t, dedicatedAboveReserve(capacity, models.CapabilityRequirement{CPUCount: 8}, 50))
		assert.False(t, dedicatedAboveReserve(capacity, models.CapabilityRequirement{CPUCount: 9}, 50))
		assert.True(t, dedicatedAboveReserve(capacity, models.CapabilityRequirement{CPUCount: 16}, 0))

		// The held CPUs count as the own CPUs of the instance. A claim that adds no CPU keeps the reserve.
		held := models.CapabilityRequirement{CPUCount: 9, Held: models.HeldCPUs{Dedicated: []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}}}
		assert.True(t, dedicatedAboveReserve(capacity, held, 50))
		held.CPUCount = 11
		assert.False(t, dedicatedAboveReserve(capacity, held, 50))
		return nil
	})
	require.NoError(t, err)
}

func TestFilterByCapabilitiesRequiresInputs(t *testing.T) {
	_, err := FilterByCapabilities(context.Background(), nil, &models.PlacementArgs{}, models.NewCandidates(nil))
	require.Error(t, err)
}

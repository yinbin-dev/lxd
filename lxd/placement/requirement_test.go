package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/features"
)

func TestDeriveCapabilityRequirement(t *testing.T) {
	devices := deviceConfig.Devices{
		"gpu1": {"type": "gpu", "gputype": "mig", "mig.gi": "2", "mig.ci": "0", "required": "false"},
		"gpu0": {"type": "gpu", "vendorid": "10de"},
		"eth0": {"type": "nic", "network": "ovn0", "acceleration": "vdpa"},
		"eth1": {"type": "nic", "network": "ovn0"},
		"mdev": {"type": "gpu", "gputype": "mdev"},
		"mig1": {"type": "gpu", "gputype": "mig", "id": "nvidia.com/mig=MIG-1234"},
		"root": {"type": "disk", "path": "/", "pool": "default"},
	}

	got, err := DeriveCapabilityRequirement(instancetype.VM, map[string]string{"limits.cpu": "8", "limits.cpu.pool": "dedicated", "limits.cpu.nodes": "0-1"}, devices)
	require.NoError(t, err)

	assert.Equal(t, []models.DeviceRequirement{
		{Device: "eth0", ResourceType: dbCluster.ResourceTypeNICAccel, MIGGI: -1, MIGCI: -1, Required: true},
		{Device: "gpu0", ResourceType: dbCluster.ResourceTypeGPUPhysical, MIGGI: -1, MIGCI: -1, VendorID: "10de", Required: true},
		{Device: "gpu1", ResourceType: dbCluster.ResourceTypeGPUMIG, MIGGI: 2, MIGCI: 0, Required: false},
		{Device: "mig1", ResourceType: dbCluster.ResourceTypeGPUMIG, MIGUUID: "MIG-1234", MIGGI: -1, MIGCI: -1, Required: true},
	}, got.Devices)
	assert.Equal(t, CPUPoolDedicated, got.CPUPool)
	assert.Equal(t, int64(8), got.CPUCount)
	assert.Equal(t, []int64{0, 1}, got.RequestedNUMANodes)
}

func TestDeriveCapabilityRequirementCPU(t *testing.T) {
	tests := []struct {
		name         string
		instanceType instancetype.Type
		config       map[string]string
		want         CapabilityRequirement
	}{
		{name: "container without limits.cpu", instanceType: instancetype.Container, config: map[string]string{}, want: CapabilityRequirement{}},
		{name: "VM without limits.cpu", instanceType: instancetype.VM, config: map[string]string{}, want: CapabilityRequirement{CPUPool: CPUPoolShared, CPUCount: 1}},
		{name: "count", instanceType: instancetype.Container, config: map[string]string{"limits.cpu": "4"}, want: CapabilityRequirement{CPUPool: CPUPoolShared, CPUCount: 4}},
		{name: "cpuset", instanceType: instancetype.Container, config: map[string]string{"limits.cpu": "0-1,4"}, want: CapabilityRequirement{CPUSet: []int64{0, 1, 4}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := DeriveCapabilityRequirement(test.instanceType, test.config, nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, *got)
		})
	}
}

func TestDeriveCapabilityRequirementDefaultVMCPUs(t *testing.T) {
	// With the feature preview, a VM without limits.cpu claims 2 CPUs.
	features.EnableForTest(t, features.CapabilityPlacement)
	got, err := DeriveCapabilityRequirement(instancetype.VM, map[string]string{}, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(2), got.CPUCount)
}

func TestDeriveCapabilityRequirementMIGSelector(t *testing.T) {
	// The pci of the parent GPU limits mig.gi and mig.ci to that GPU.
	got, err := DeriveCapabilityRequirement(instancetype.Container, map[string]string{}, deviceConfig.Devices{
		"mig0": {"type": "gpu", "gputype": "mig", "pci": "41:00.0", "mig.gi": "1", "mig.ci": "0"},
	})
	require.NoError(t, err)
	require.Len(t, got.Devices, 1)
	assert.Equal(t, "0000:41:00.0", got.Devices[0].ParentPCI)

	// An indexed CDI id names a MIG device by its position on one host, so placement rejects it.
	_, err = DeriveCapabilityRequirement(instancetype.Container, map[string]string{}, deviceConfig.Devices{
		"mig0": {"type": "gpu", "gputype": "mig", "id": "nvidia.com/mig=0:1"},
	})
	assert.ErrorContains(t, err, "Indexed MIG CDI id")
}

package inventory

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/device/cdi"
	"github.com/canonical/lxd/shared/api"
)

func TestRows(t *testing.T) {
	gpus := &api.ResourcesGPU{Cards: []api.ResourcesGPUCard{
		// A GPU in MIG mode with two MIG devices.
		{VendorID: "10de", ProductID: "2331", PCIAddress: "0000:01:00.0", NUMANode: 0},
		// Two whole GPUs of one model on node 1.
		{VendorID: "10de", ProductID: "2331", PCIAddress: "0000:81:00.0", NUMANode: 1},
		{VendorID: "10de", ProductID: "2331", PCIAddress: "0000:82:00.0", NUMANode: 1},
		// A GPU with 4 VFs enabled, and one that supports VFs but has none enabled.
		{VendorID: "1002", ProductID: "73a1", PCIAddress: "0000:83:00.0", NUMANode: 1, SRIOV: &api.ResourcesGPUCardSRIOV{CurrentVFs: 4, MaximumVFs: 16}},
		{VendorID: "1002", ProductID: "73a1", PCIAddress: "0000:84:00.0", NUMANode: 1, SRIOV: &api.ResourcesGPUCardSRIOV{CurrentVFs: 0, MaximumVFs: 16}},
	}}

	network := &api.ResourcesNetwork{Cards: []api.ResourcesNetworkCard{
		{PCIAddress: "0000:41:00.0", NUMANode: 0, SRIOV: &api.ResourcesNetworkCardSRIOV{CurrentVFs: 8}},
		{PCIAddress: "0000:41:00.1", NUMANode: 0, SRIOV: &api.ResourcesNetworkCardSRIOV{CurrentVFs: 8}},
		{PCIAddress: "0000:c1:00.0", NUMANode: 1, SRIOV: &api.ResourcesNetworkCardSRIOV{CurrentVFs: 0}},
		{PCIAddress: "0000:c2:00.0", NUMANode: 1},
	}}

	listMIG := func(pciAddress string) (bool, []cdi.MIGDevice, error) {
		if pciAddress != "0000:01:00.0" {
			return false, nil, nil
		}

		return true, []cdi.MIGDevice{{UUID: "MIG-a", GI: 1, CI: 0}, {UUID: "MIG-b", GI: 2, CI: 0}}, nil
	}

	rows, err := Rows(Host{GPU: gpus, Network: network}, []Source{GPUSource{ListMIG: listMIG}, NICSource{}})
	require.NoError(t, err)

	type summary struct {
		resourceType dbCluster.ResourceType
		groupKey     string
		numaNode     int64
		capacity     int64
	}

	got := make([]summary, 0, len(rows))
	for _, row := range rows {
		got = append(got, summary{row.ResourceType, row.GroupKey, row.NUMANode, row.Capacity})
	}

	assert.Equal(t, []summary{
		{dbCluster.ResourceTypeGPUMIG, "MIG-a", 0, 1},
		{dbCluster.ResourceTypeGPUMIG, "MIG-b", 0, 1},
		{dbCluster.ResourceTypeGPUPhysical, "1002:73a1@numa1", 1, 1},
		{dbCluster.ResourceTypeGPUPhysical, "10de:2331@numa1", 1, 2},
		{dbCluster.ResourceTypeGPUSRIOV, "1002:73a1@numa1", 1, 4},
		{dbCluster.ResourceTypeNICAccel, "numa0", 0, 16},
	}, got)

	assert.Equal(t, "0000:01:00.0", rows[0].PCIAddress)
	require.NotNil(t, rows[1].MIGGI)
	assert.Equal(t, int64(2), *rows[1].MIGGI)
	assert.JSONEq(t, `{"vendor":"10de","product":"2331","cards":[{"pci":"0000:81:00.0"},{"pci":"0000:82:00.0"}]}`, rows[3].Attributes)
}

func TestGPUSourceMIGError(t *testing.T) {
	gpus := &api.ResourcesGPU{Cards: []api.ResourcesGPUCard{
		{VendorID: "10de", ProductID: "2331", PCIAddress: "0000:01:00.0"},
		{VendorID: "10de", ProductID: "2331", PCIAddress: "0000:02:00.0", Driver: "vfio-pci"},
	}}

	listMIG := func(string) (bool, []cdi.MIGDevice, error) { return false, nil, errors.New("NVML failure") }

	// Without stored MIG rows, the GPU that the driver cannot read and the GPU that is bound to vfio-pci are whole GPUs.
	rows, err := GPUSource{ListMIG: listMIG}.Rows(Host{GPU: gpus})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, dbCluster.ResourceTypeGPUPhysical, rows[0].ResourceType)
	assert.Equal(t, int64(2), rows[0].Capacity)

	// The GPU that the driver cannot read keeps its stored MIG rows.
	stored := []dbCluster.InventoryRow{
		{
			ResourceType: dbCluster.ResourceTypeGPUMIG,
			GroupKey:     "MIG-a",
			PCIAddress:   "0000:01:00.0",
			Capacity:     1,
		},
		{
			ResourceType: dbCluster.ResourceTypeGPUMIG,
			GroupKey:     "MIG-b",
			PCIAddress:   "0000:03:00.0",
			Capacity:     1,
		},
	}

	rows, err = GPUSource{ListMIG: listMIG, StoredMIG: stored}.Rows(Host{GPU: gpus})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, stored[0], rows[0])
	assert.Equal(t, dbCluster.ResourceTypeGPUPhysical, rows[1].ResourceType)
	assert.Equal(t, int64(1), rows[1].Capacity)
}

func TestRowsWithoutResources(t *testing.T) {
	// A host without GPU or network resources gives no rows.
	rows, err := Rows(Host{}, []Source{GPUSource{}, NICSource{}})
	require.NoError(t, err)
	assert.Empty(t, rows)

	// A GPU source without a MIG device lister fails.
	gpus := &api.ResourcesGPU{Cards: []api.ResourcesGPUCard{{VendorID: "10de", PCIAddress: "0000:01:00.0"}}}
	_, err = Rows(Host{GPU: gpus}, []Source{GPUSource{}})
	assert.Error(t, err)
}

func TestGPUCards(t *testing.T) {
	cards, err := GPUCards(`{"vendor":"10de","product":"2331","cards":[{"pci":"0000:81:00.0"},{"pci":"0000:82:00.0","vfs":4}]}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"0000:81:00.0", "0000:82:00.0"}, cards)

	cards, err = GPUCards(`{"vendor":"10de","product":"2331"}`)
	require.NoError(t, err)
	assert.Empty(t, cards)

	_, err = GPUCards("")
	assert.Error(t, err)
}

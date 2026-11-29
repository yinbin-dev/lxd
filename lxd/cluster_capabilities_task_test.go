package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/shared/api"
)

func TestDevicesWithoutNUMANode(t *testing.T) {
	gpus := &api.ResourcesGPU{Cards: []api.ResourcesGPUCard{{PCIAddress: "0000:01:00.0"}, {PCIAddress: "0000:81:00.0"}}}
	network := &api.ResourcesNetwork{Cards: []api.ResourcesNetworkCard{{PCIAddress: "0000:41:00.0"}, {PCIAddress: ""}}}
	hasNUMANode := func(pciAddress string) (bool, error) { return pciAddress == "0000:81:00.0", nil }

	counts, err := devicesWithoutNUMANode(gpus, network, 2, hasNUMANode)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu": 1, "nic": 1}, counts)

	// On a member with one NUMA node, node 0 is correct, and nothing counts.
	counts, err = devicesWithoutNUMANode(gpus, network, 1, hasNUMANode)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu": 0, "nic": 0}, counts)
}

func TestNumaNodeCount(t *testing.T) {
	cpu := &api.ResourcesCPU{
		Sockets: []api.ResourcesCPUSocket{{
			Cores: []api.ResourcesCPUCore{
				{Threads: []api.ResourcesCPUThread{{NUMANode: 0}, {NUMANode: 0}}},
				{Threads: []api.ResourcesCPUThread{{NUMANode: 1}}},
			},
		}},
	}

	assert.Equal(t, 2, numaNodeCount(cpu))
	assert.Equal(t, 0, numaNodeCount(&api.ResourcesCPU{}))
}

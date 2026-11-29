package main

import (
	"context"
	"fmt"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/device/cdi"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement/inventory"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
)

// inventorySources are the sources of the device inventory of the member.
var inventorySources = []inventory.Source{
	inventory.GPUSource{ListMIG: cdi.ListMIGDevices},
	inventory.NICSource{},
}

// devicesWithoutNUMANode returns the number of GPUs and of network cards for which the kernel reports no NUMA node,
// by device type. On a member with one NUMA node, node 0 is correct for such a device, and the counts are 0.
func devicesWithoutNUMANode(gpus *api.ResourcesGPU, network *api.ResourcesNetwork, numaNodes int, hasNUMANode func(pciAddress string) (bool, error)) (map[string]int, error) {
	counts := map[string]int{"gpu": 0, "nic": 0}
	if numaNodes <= 1 {
		return counts, nil
	}

	addresses := map[string][]string{}
	for _, card := range gpus.Cards {
		addresses["gpu"] = append(addresses["gpu"], card.PCIAddress)
	}

	for _, card := range network.Cards {
		addresses["nic"] = append(addresses["nic"], card.PCIAddress)
	}

	for deviceType, list := range addresses {
		for _, address := range list {
			if address == "" {
				continue
			}

			known, err := hasNUMANode(address)
			if err != nil {
				return nil, err
			}

			if !known {
				counts[deviceType]++
			}
		}
	}

	return counts, nil
}

// numaNodeCount returns the number of NUMA nodes that hold the CPUs of cpu.
func numaNodeCount(cpu *api.ResourcesCPU) int {
	nodes := map[uint64]bool{}
	for _, socket := range cpu.Sockets {
		for _, core := range socket.Cores {
			for _, thread := range core.Threads {
				nodes[thread.NUMANode] = true
			}
		}
	}

	return len(nodes)
}

// discoverResourceInventory writes the GPU and NIC inventory of the local member to the cluster database.
func discoverResourceInventory(ctx context.Context, s *state.State) error {
	gpus, err := resources.GetGPU()
	if err != nil {
		return fmt.Errorf("Failed reading the GPUs: %w", err)
	}

	network, err := resources.GetNetwork()
	if err != nil {
		return fmt.Errorf("Failed reading the network cards: %w", err)
	}

	host := inventory.Host{
		GPU:     gpus,
		Network: network,
	}

	rows, err := inventory.Rows(host, inventorySources)
	if err != nil {
		return err
	}

	cpu, err := resources.GetCPU()
	if err != nil {
		return fmt.Errorf("Failed reading the CPUs: %w", err)
	}

	counts, err := devicesWithoutNUMANode(gpus, network, numaNodeCount(cpu), resources.PCIDeviceHasNUMANode)
	if err != nil {
		return err
	}

	for deviceType, count := range counts {
		metrics.SetCapabilityGauge(metrics.DevicesWithoutNUMANode, map[string]string{"device_type": deviceType}, float64(count))
	}

	return s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), tx.GetNodeID(), rows)
	})
}

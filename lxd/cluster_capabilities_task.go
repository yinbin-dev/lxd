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

// discoverResourceInventory writes the GPU and NIC inventory and the CPU classification of the local member to the
// cluster database.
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

	err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), tx.GetNodeID(), rows)
	})
	if err != nil {
		return err
	}

	_, err = classifyMemberCPUs(ctx, s)
	if err != nil {
		return fmt.Errorf("Failed classifying the CPUs: %w", err)
	}

	return nil
}

// sameCPUClassification reports whether the CPU rows and the cpu_shared rows of a member agree with classification.
func sameCPUClassification(cpus []dbCluster.CPURow, shared []dbCluster.InventoryRow, classification inventory.CPUClassification) bool {
	if len(cpus) != len(classification.CPUs) || len(shared) != len(classification.Shared) {
		return false
	}

	for i, cpu := range cpus {
		want := classification.CPUs[i]
		if cpu.CPU != want.CPU || cpu.Core != want.Core || cpu.L2Domain != want.L2Domain || cpu.CacheDomain != want.CacheDomain || cpu.NUMANode != want.NUMANode || cpu.Pool != want.Pool {
			return false
		}
	}

	wantShared := make(map[string]dbCluster.InventoryRow, len(classification.Shared))
	for _, row := range classification.Shared {
		wantShared[row.GroupKey] = row
	}

	for _, row := range shared {
		want, ok := wantShared[row.GroupKey]
		if !ok || row.NUMANode != want.NUMANode || row.Capacity != want.Capacity || row.Overcommit != want.Overcommit {
			return false
		}
	}

	return true
}

// classifyMemberCPUs writes the CPU classification of the local member. A member without a classification gets one.
// A classified member gets a new classification only when it is evacuated and no instance holds a CPU claim on it.
// Thus, the CPU split of a member does not change while instances run on it.
func classifyMemberCPUs(ctx context.Context, s *state.State) (*inventory.CPUClassification, error) {
	cpu, err := resources.GetCPU()
	if err != nil {
		return nil, fmt.Errorf("Failed reading the CPUs: %w", err)
	}

	cacheDomains, err := resources.GetCPUCacheDomains()
	if err != nil {
		return nil, fmt.Errorf("Failed reading the CPU caches: %w", err)
	}

	var written *inventory.CPUClassification
	err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
		if err != nil {
			return err
		}

		pools, err := inventory.ParseCPUPoolConfig(member.Config)
		if err != nil {
			return err
		}

		classification := inventory.ClassifyCPUs(cpu, cacheDomains, pools)

		cpus, err := dbCluster.GetNodeCPUs(ctx, tx.Tx(), member.ID)
		if err != nil {
			return err
		}

		if len(cpus) > 0 {
			if member.State != db.ClusterMemberStateEvacuated {
				return nil
			}

			hasClaims, err := dbCluster.NodeHasCPUClaims(ctx, tx.Tx(), member.ID)
			if err != nil {
				return err
			}

			shared, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), member.ID, dbCluster.ResourceTypeCPUShared)
			if err != nil {
				return err
			}

			if hasClaims || sameCPUClassification(cpus, shared, classification) {
				return nil
			}
		}

		err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), member.ID, classification.CPUs, classification.Shared)
		if err != nil {
			return err
		}

		written = &classification
		return nil
	})
	if err != nil {
		return nil, err
	}

	return written, nil
}

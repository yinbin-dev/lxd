package main

import (
	"context"
	"fmt"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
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

	classification, err := classifyMemberCPUs(ctx, s, cpu)
	if err != nil {
		return fmt.Errorf("Failed classifying the CPUs: %w", err)
	}

	return recordCPUClassificationWarnings(ctx, s, classification)
}

// recordCPUClassificationWarnings records the warnings of the CPU classification of the local member, and sets the
// lxd_cpu_topology_unknown gauge.
func recordCPUClassificationWarnings(ctx context.Context, s *state.State, classification inventory.CPUClassification) error {
	topologyUnknown := 0.0
	if !classification.TopologyUsable {
		topologyUnknown = 1
	}

	metrics.SetCapabilityGauge(metrics.CPUTopologyUnknown, nil, topologyUnknown)

	return s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		if classification.Orphans > 0 {
			message := fmt.Sprintf("%d CPUs could not join the dedicated pool because their physical core is only partly available; exclude whole sibling pairs to avoid this", classification.Orphans)
			err := tx.UpsertWarningLocalNode(ctx, "", "", -1, warningtype.ResourcesCPUExcludeNotSiblingAligned, message)
			if err != nil {
				return err
			}
		}

		if !classification.TopologyUsable {
			message := "The host reports no usable core topology; dedicated CPUs of different instances can share a physical core"
			err := tx.UpsertWarningLocalNode(ctx, "", "", -1, warningtype.ResourcesCPUTopologyUnknown, message)
			if err != nil {
				return err
			}
		}

		return nil
	})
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

// recordCPUClassificationNotApplied records ResourcesCPUClassificationNotApplied on the local member in tx, with cause
// as the reason why the member keeps its stored CPU classification.
func recordCPUClassificationNotApplied(ctx context.Context, tx *db.ClusterTx, cause string) error {
	message := "The member keeps a CPU classification that differs from its host and its config, because " + cause
	return tx.UpsertWarningLocalNode(ctx, "", "", -1, warningtype.ResourcesCPUClassificationNotApplied, message)
}

// storedCPUClassification returns the classification that the stored rows cpus and shared of a member give. computed
// is the classification of the host at this time. It gives the core topology of the host when each stored core has
// one CPU.
func storedCPUClassification(cpus []dbCluster.CPURow, shared []dbCluster.InventoryRow, computed inventory.CPUClassification) inventory.CPUClassification {
	stored := inventory.CPUClassification{
		CPUs:           cpus,
		Shared:         shared,
		TopologyUsable: hasMultiCPUCore(cpus) || (computed.TopologyUsable && !hasMultiCPUCore(computed.CPUs)),
	}

	// A core with an excluded CPU sends its other CPUs to the shared pool.
	partial := map[int64]bool{}
	for _, cpu := range cpus {
		if cpu.Pool == dbCluster.ResourceTypeCPUExcluded {
			partial[cpu.Core] = true
		}
	}

	for _, cpu := range cpus {
		if partial[cpu.Core] && cpu.Pool == dbCluster.ResourceTypeCPUShared {
			stored.Orphans++
		}
	}

	return stored
}

// hasMultiCPUCore reports whether a core of cpus has more than one CPU.
func hasMultiCPUCore(cpus []dbCluster.CPURow) bool {
	seen := map[int64]bool{}
	for _, cpu := range cpus {
		if seen[cpu.Core] {
			return true
		}

		seen[cpu.Core] = true
	}

	return false
}

// classifyMemberCPUs writes the CPU classification of cpu and the member config for the local member, and returns the
// classification in effect. A member without a classification gets one. A classified member gets a new classification
// only when it is evacuated and no instance holds a CPU claim on it. Thus, the CPU split of a member does not change
// while instances run on it. A member that keeps a different classification gets ResourcesCPUClassificationNotApplied.
func classifyMemberCPUs(ctx context.Context, s *state.State, cpu *api.ResourcesCPU) (inventory.CPUClassification, error) {
	cacheDomains, err := resources.GetCPUCacheDomains()
	if err != nil {
		return inventory.CPUClassification{}, fmt.Errorf("Failed reading the CPU caches: %w", err)
	}

	var classification inventory.CPUClassification
	err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
		if err != nil {
			return err
		}

		pools, err := inventory.ParseCPUPoolConfig(member.Config)
		if err != nil {
			return err
		}

		classification = inventory.ClassifyCPUs(cpu, cacheDomains, pools)

		cpus, err := dbCluster.GetNodeCPUs(ctx, tx.Tx(), member.ID)
		if err != nil {
			return err
		}

		if len(cpus) > 0 {
			shared, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), member.ID, dbCluster.ResourceTypeCPUShared)
			if err != nil {
				return err
			}

			if sameCPUClassification(cpus, shared, classification) {
				return nil
			}

			if member.State != db.ClusterMemberStateEvacuated {
				classification = storedCPUClassification(cpus, shared, classification)
				return recordCPUClassificationNotApplied(ctx, tx, "the member is not evacuated")
			}

			hasClaims, err := dbCluster.NodeHasCPUClaims(ctx, tx.Tx(), member.ID)
			if err != nil {
				return err
			}

			if hasClaims {
				classification = storedCPUClassification(cpus, shared, classification)
				return recordCPUClassificationNotApplied(ctx, tx, "instances hold CPU claims on the member")
			}
		}

		return dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), member.ID, classification.CPUs, classification.Shared)
	})
	if err != nil {
		return inventory.CPUClassification{}, err
	}

	return classification, nil
}

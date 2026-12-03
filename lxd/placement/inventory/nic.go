package inventory

import (
	"fmt"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// NICSource gives the nic_accel rows of the network cards of the host.
type NICSource struct{}

// Rows returns the accelerated NIC inventory rows of host.
func (NICSource) Rows(host Host) ([]dbCluster.InventoryRow, error) {
	if host.Network == nil {
		return nil, nil
	}

	// An accelerated NIC is a network card with VFs enabled. The VFs of all such cards on one NUMA node are one
	// group, because LXD selects the VF of a device at each start.
	nicVFs := map[uint64]int64{}
	for _, card := range host.Network.Cards {
		if card.SRIOV == nil || card.SRIOV.CurrentVFs == 0 {
			continue
		}

		nicVFs[card.NUMANode] += int64(card.SRIOV.CurrentVFs)
	}

	rows := make([]dbCluster.InventoryRow, 0, len(nicVFs))
	for numaNode, vfs := range nicVFs {
		rows = append(rows, dbCluster.InventoryRow{
			ResourceType: dbCluster.ResourceTypeNICAccel,
			GroupKey:     fmt.Sprintf("numa%d", numaNode),
			NUMANode:     int64(numaNode),
			Capacity:     vfs,
		})
	}

	return rows, nil
}

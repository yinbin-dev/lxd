package device

import (
	"context"
	"fmt"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/shared/features"
)

// claimedUnit returns the unit that the capability claim of the instance holds for this device, and false when the
// device has no claim or capability placement is off. It returns an error when it cannot read the claim.
func (d *deviceCommon) claimedUnit() (dbCluster.DeviceClaim, bool, error) {
	if !features.IsEnabled(features.CapabilityPlacement) || d.inst == nil || d.state == nil {
		return dbCluster.DeviceClaim{}, false, nil
	}

	var claim dbCluster.InstanceClaim
	err := d.state.DB.Cluster.Transaction(context.TODO(), func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		claim, err = dbCluster.GetInstanceClaim(ctx, tx.Tx(), tx.GetNodeID(), int64(d.inst.ID()))
		return err
	})
	if err != nil {
		return dbCluster.DeviceClaim{}, false, fmt.Errorf("Failed reading the claim of device %q: %w", d.name, err)
	}

	unit, ok := claim.Devices[d.name]
	return unit, ok, nil
}

// claimedRow returns the inventory row of unit, the unit that the capability claim holds for this device.
func (d *deviceCommon) claimedRow(unit dbCluster.DeviceClaim) (dbCluster.InventoryRow, error) {
	var rows []dbCluster.InventoryRow
	err := d.state.DB.Cluster.Transaction(context.TODO(), func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		rows, err = dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), tx.GetNodeID(), unit.ResourceType)
		return err
	})
	if err != nil {
		return dbCluster.InventoryRow{}, fmt.Errorf("Failed reading the claimed inventory row of device %q: %w", d.name, err)
	}

	for _, row := range rows {
		if row.ID == unit.InventoryID {
			return row, nil
		}
	}

	return dbCluster.InventoryRow{}, fmt.Errorf("The claimed inventory row of device %q does not exist", d.name)
}

// claimedNUMANode returns the NUMA node of the unit that the claim holds for this device, and false without a claim.
// It returns an error when it cannot read the claim.
func (d *deviceCommon) claimedNUMANode() (int64, bool, error) {
	unit, ok, err := d.claimedUnit()
	if err != nil || !ok {
		return 0, false, err
	}

	return unit.NUMANode, true, nil
}

// errNoFreeUnitOnNode returns the start error of a device whose claimed NUMA node has no free unit of resourceType.
func errNoFreeUnitOnNode(resourceType string, node int64) error {
	return fmt.Errorf("No free %s on NUMA node %d", resourceType, node)
}

// claimNodeOfGPU returns the NUMA node of the claim of a gpu device, as claimedNUMANode does. A gpu device that names
// its GPU with pci or id selects one GPU already, so the node does not narrow it.
func (d *deviceCommon) claimNodeOfGPU() (int64, bool, error) {
	node, ok, err := d.claimedNUMANode()
	if err != nil || d.config["pci"] != "" || d.config["id"] != "" {
		return 0, false, err
	}

	return node, ok, nil
}

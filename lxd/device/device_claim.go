package device

import (
	"context"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/shared/features"
)

// claimedUnit returns the unit that the capability claim of the instance holds for this device, and false when the
// device has no claim or capability placement is off.
func (d *deviceCommon) claimedUnit() (dbCluster.DeviceClaim, bool) {
	if !features.IsEnabled(features.CapabilityPlacement) || d.inst == nil || d.state == nil {
		return dbCluster.DeviceClaim{}, false
	}

	var claim dbCluster.InstanceClaim
	err := d.state.DB.Cluster.Transaction(context.TODO(), func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		claim, err = dbCluster.GetInstanceClaim(ctx, tx.Tx(), tx.GetNodeID(), int64(d.inst.ID()))
		return err
	})
	if err != nil {
		d.logger.Warn("Failed reading the claim of the device", map[string]any{"err": err})
		return dbCluster.DeviceClaim{}, false
	}

	unit, ok := claim.Devices[d.name]
	return unit, ok
}

// claimedNUMANode returns the NUMA node of the unit that the claim holds for this device, and false without a claim.
func (d *deviceCommon) claimedNUMANode() (int64, bool) {
	unit, ok := d.claimedUnit()
	if !ok {
		return 0, false
	}

	return unit.NUMANode, true
}

package placement

import (
	"context"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/metrics"
)

// WriteClaim writes plan for the instance with instanceID, in the transaction that read the rows of the plan. Each
// write is guarded, so a unit that a different transaction took makes the write fail. A nil plan writes nothing.
func WriteClaim(ctx context.Context, tx *db.ClusterTx, plan *ClaimPlan, instanceID int64) error {
	if plan == nil {
		return nil
	}

	err := dbCluster.ClaimDedicatedCPUs(ctx, tx.Tx(), plan.Member.ID, instanceID, plan.DedicatedCPUs)
	if err != nil {
		return err
	}

	for _, unit := range plan.Units {
		err := dbCluster.ClaimUnits(ctx, tx.Tx(), unit.InventoryID, unit.Quantity, instanceID, unit.Device)
		if err != nil {
			return err
		}
	}

	tx.OnCommit(func() { recordPlanMetrics(plan) })
	return nil
}

// recordPlanMetrics counts the preferences that plan does not supply.
func recordPlanMetrics(plan *ClaimPlan) {
	for _, unmet := range plan.Unmet {
		metrics.IncreaseCapabilityCounter(metrics.PlacementPreferenceUnmetTotal, map[string]string{
			"resource_type": dbCluster.ResourceTypeName(unmet.ResourceType),
			"reason":        unmet.Reason,
		})
	}
}

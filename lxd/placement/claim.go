package placement

import (
	"context"
	"slices"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/metrics"
)

// writeClaim writes plan for the instance with instanceID, in the transaction that read the rows of the plan. Each
// write is guarded, so a unit that a different transaction took makes the write fail. A nil plan writes nothing.
func writeClaim(ctx context.Context, tx *db.ClusterTx, plan *ClaimPlan, instanceID int64) error {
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

// recordPlanMetrics counts the preferences that plan does not supply, and the locality of the claim.
func recordPlanMetrics(plan *ClaimPlan) {
	for _, unmet := range plan.Unmet {
		metrics.IncreaseCapabilityCounter(metrics.PlacementPreferenceUnmetTotal, map[string]string{
			"resource_type": dbCluster.ResourceTypeName(unmet.ResourceType),
			"reason":        unmet.Reason,
		})
	}

	recordLocalityMetrics(plan)
}

// recordLocalityMetrics counts each claimed accelerator whose NUMA node does not hold all CPUs of the claim, and a
// CPU claim without an accelerator that uses more than one NUMA node.
func recordLocalityMetrics(plan *ClaimPlan) {
	if plan.CPUCount == 0 {
		return
	}

	accelerators := 0
	for _, unit := range plan.Units {
		if unit.ResourceType == dbCluster.ResourceTypeCPUShared || unit.Device == "" {
			continue
		}

		accelerators++
		local := plan.CPUsOn(unit.NUMANode, plan.CPUNode)
		if local == plan.CPUCount {
			continue
		}

		alignment := "none"
		if local > 0 {
			alignment = "partial"
		}

		reason := "capacity"
		switch {
		case !slices.Contains(plan.AllowedNodes, unit.NUMANode):
			reason = "requested_nodes"
		case plan.N != nil && unit.NUMANode != *plan.N:
			reason = "other_accelerator"
		}

		metrics.IncreaseCapabilityCounter(metrics.PlacementCapabilityUnpinnedTotal, map[string]string{
			"resource_type": dbCluster.ResourceTypeName(unit.ResourceType),
			"alignment":     alignment,
			"reason":        reason,
		})
	}

	if accelerators > 0 {
		return
	}

	nodes := map[int64]bool{}
	for _, node := range plan.CPUNode {
		nodes[node] = true
	}

	pool := CPUPoolDedicated
	for _, unit := range plan.Units {
		if unit.ResourceType == dbCluster.ResourceTypeCPUShared {
			nodes[unit.NUMANode] = true
			pool = CPUPoolShared
		}
	}

	if len(nodes) > 1 {
		metrics.IncreaseCapabilityCounter(metrics.PlacementCPUSpannedNodesTotal, map[string]string{"pool": pool})
	}
}

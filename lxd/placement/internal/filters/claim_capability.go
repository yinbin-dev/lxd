package filters

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

// claimRungs returns the rungs of the requirement, best first. The rungs are ordered by (pool, fit on one node,
// preferred NICs supplied, preferred GPUs supplied). A required device, or no device, adds no rungs.
func claimRungs(requirement models.CapabilityRequirement) []models.ClaimRung {
	pools := []string{models.CPUPoolShared}
	switch {
	case len(requirement.CPUSet) > 0 || requirement.CPUPool == "" || requirement.CPUCount == 0:
		pools = []string{""}
	case requirement.CPUPool == models.CPUPoolPreferDedicated:
		pools = []string{models.CPUPoolDedicated, models.CPUPoolShared}
	case requirement.CPUPool == models.CPUPoolDedicated:
		pools = []string{models.CPUPoolDedicated}
	}

	preferred := map[*models.UnitFamily]int{}
	for _, device := range requirement.Devices {
		family := device.Family()
		if !device.Required && family != nil {
			preferred[family]++
		}
	}

	// The ladder of each family gives the numbers of its preferred devices that get a unit.
	gpus := models.FamilyGPU.Ladder.Steps(preferred[models.FamilyGPU])
	nics := models.FamilyNIC.Ladder.Steps(preferred[models.FamilyNIC])

	rungs := make([]models.ClaimRung, 0, len(pools)*2*len(nics)*len(gpus))
	for _, pool := range pools {
		for _, fits := range []bool{true, false} {
			for _, nic := range nics {
				for _, gpu := range gpus {
					rungs = append(rungs, models.ClaimRung{
						Pool:          pool,
						FitsOnOneNode: fits,
						NICs:          nic,
						GPUs:          gpu == preferred[models.FamilyGPU],
					})
				}
			}
		}
	}

	return rungs
}

// planRank is the rank of a plan in its tier. A lower value is better in each field, in field order.
type planRank struct {
	pool        int   // The index of the pool in the pools of the requirement.
	spans       bool  // True when the units do not fit on one node.
	gpuNodeCPUs int64 // The negative of the CPUs on the node of a required GPU.
	nics        int   // The negative of the preferred NICs supplied.
	noGPUs      bool  // True when the preferred GPUs get no unit.
	freeGPU     bool  // True when a request without a GPU goes to a member with a free GPU.
}

// compare returns -1 when r is better than o, 1 when o is better, and 0 when they are equal.
func (r planRank) compare(o planRank) int {
	boolean := func(b bool) int {
		if b {
			return 1
		}

		return 0
	}

	return cmp.Or(
		cmp.Compare(r.pool, o.pool),
		cmp.Compare(boolean(r.spans), boolean(o.spans)),
		cmp.Compare(r.gpuNodeCPUs, o.gpuNodeCPUs),
		cmp.Compare(r.nics, o.nics),
		cmp.Compare(boolean(r.noGPUs), boolean(o.noGPUs)),
		cmp.Compare(boolean(r.freeGPU), boolean(o.freeGPU)),
	)
}

// rankOf returns the rank of plan. freeGPU tells if the member has a free whole GPU or GPU VF above the reserve.
func rankOf(requirement models.CapabilityRequirement, plan *models.ClaimPlan, freeGPU bool) planRank {
	pool := 0
	if requirement.CPUPool == models.CPUPoolPreferDedicated && plan.Rung.Pool == models.CPUPoolShared {
		pool = 1
	}

	return planRank{
		pool:        pool,
		spans:       !plan.Rung.FitsOnOneNode,
		gpuNodeCPUs: -plan.GPUNodeCPUs,
		nics:        -plan.Rung.NICs,
		noGPUs:      !plan.Rung.GPUs,
		freeGPU:     !requirement.HasGPU() && freeGPU,
	}
}

// hasFreeWholeGPU reports whether the member has a free unit of a whole kind, a GPU or a GPU VF, that a preferred
// device can get: the cluster stays at its GPU reserve after a claim of the unit.
func hasFreeWholeGPU(capacity dbCluster.MemberCapacity, reserve clusterReserve) bool {
	for _, row := range capacity.Devices {
		kind, ok := models.KindOf(row.ResourceType)
		if !ok || !kind.Whole() || row.Free() == 0 {
			continue
		}

		device := models.DeviceRequirement{
			ResourceType: row.ResourceType,
			VendorID:     row.Vendor,
			ProductID:    row.Product,
			MIGGI:        -1,
			MIGCI:        -1,
		}

		if reserve.allows(device, nil) {
			return true
		}
	}

	return false
}

// loadClusterReserve reads the GPU and NIC units of the members that can take instances: the candidates, and each
// other member that is online and not evacuated.
func loadClusterReserve(ctx context.Context, tx *db.ClusterTx, args *models.PlacementArgs, candidates models.Candidates) (clusterReserve, error) {
	reserve := clusterReserve{reserves: args.Reserves}

	members, err := tx.GetNodes(ctx)
	if err != nil {
		return clusterReserve{}, err
	}

	threshold, err := tx.GetNodeOfflineThreshold(ctx)
	if err != nil {
		return clusterReserve{}, err
	}

	candidateIDs := map[int64]bool{}
	for _, candidate := range candidates.All() {
		candidateIDs[candidate.ID] = true
	}

	var nodeIDs []int64
	for _, member := range members {
		if !candidateIDs[member.ID] && (member.State == db.ClusterMemberStateEvacuated || member.IsOffline(threshold)) {
			continue
		}

		nodeIDs = append(nodeIDs, member.ID)
	}

	reserve.units, err = dbCluster.GetClusterDeviceUnits(ctx, tx.Tx(), nodeIDs)
	if err != nil {
		return clusterReserve{}, err
	}

	return reserve, nil
}

// ClaimCapability selects the member and the units of the claim, and puts them in args.ClaimPlan. It writes
// nothing. It keeps the candidate tiers of the earlier stages: it selects in the first tier where a candidate can
// supply a rung. In one tier, the plan with the best rank wins, and on a tie, the candidate with the lower load.
func ClaimCapability(ctx context.Context, tx *db.ClusterTx, args *models.PlacementArgs, candidates models.Candidates) (models.Candidates, error) {
	if args.Capability == nil {
		return models.Candidates{}, errors.New("Missing capability requirement")
	}

	requirement := *args.Capability
	rungs := claimRungs(requirement)

	reserve, err := loadClusterReserve(ctx, tx, args, candidates)
	if err != nil {
		return models.Candidates{}, err
	}

	capacities, err := memberCapacities(ctx, tx, args, candidates.All())
	if err != nil {
		return models.Candidates{}, err
	}

	for i, tier := range candidates.Tiers() {
		var best *models.ClaimPlan
		var bestRank planRank
		var tierPlanners []planner
		for _, candidate := range tier {
			capacity := capacities[candidate.ID]
			p := newPlanner(requirement, capacity, candidate, reserve)
			tierPlanners = append(tierPlanners, p)

			for _, rung := range rungs {
				if rung.Pool == models.CPUPoolDedicated && requirement.CPUPool == models.CPUPoolPreferDedicated &&
					!dedicatedAboveReserve(capacity, requirement.CPUCount, dedicatedReserve(candidate)) {
					continue
				}

				plan := p.plan(rung)
				if plan == nil {
					continue
				}

				rank := rankOf(requirement, plan, hasFreeWholeGPU(capacity, reserve))
				if best == nil || rank.compare(bestRank) < 0 {
					best = plan
					bestRank = rank
				}

				break
			}

			if best != nil && best.Rung == rungs[0] && !bestRank.freeGPU {
				break // No candidate in this tier can do better.
			}
		}

		if best != nil {
			// The reason of an unmet preference also looks at the lower tiers: a unit there lost to the tier order.
			considered := tierPlanners
			devices, pool := unmetPreferences(requirement, best)
			if len(devices) > 0 || pool {
				for _, lower := range candidates.Tiers()[i+1:] {
					for _, candidate := range lower {
						considered = append(considered, newPlanner(requirement, capacities[candidate.ID], candidate, reserve))
					}
				}
			}

			recordUnmet(requirement, best, considered)
			args.ClaimPlan = best
			return models.NewCandidates([]db.NodeInfo{best.Member}), nil
		}
	}

	// FilterByCapabilities kept only candidates that can supply a rung, in the same transaction. Thus, this line runs
	// only when the two stages disagree.
	return models.Candidates{}, &NoCandidatesError{Reason: fmt.Sprintf("No candidate can supply the capability claim of %d rungs", len(rungs))}
}

// unmetPreferences returns the preferred devices of the requirement that plan does not supply, and whether plan does
// not supply the dedicated pool of a prefer_dedicated request.
func unmetPreferences(requirement models.CapabilityRequirement, plan *models.ClaimPlan) ([]models.DeviceRequirement, bool) {
	supplied := map[string]bool{}
	for _, unit := range plan.Units {
		if unit.Device != "" {
			supplied[unit.Device] = true
		}
	}

	var devices []models.DeviceRequirement
	for _, device := range requirement.Devices {
		if !device.Required && !supplied[device.Device] {
			devices = append(devices, device)
		}
	}

	return devices, requirement.CPUPool == models.CPUPoolPreferDedicated && plan.Rung.Pool == models.CPUPoolShared
}

// recordUnmet sets the reason of each preferred device that the plan does not supply: rank when a candidate in
// considered could supply it, reserve when only the reserve kept a free unit, and capacity if not.
func recordUnmet(requirement models.CapabilityRequirement, plan *models.ClaimPlan, considered []planner) {
	devices, _ := unmetPreferences(requirement, plan)
	for _, device := range devices {
		reason := "capacity"
		for _, p := range considered {
			if freeMatchingUnits(p.capacity, device) == 0 {
				continue
			}

			if p.reserve.allows(device, nil) {
				reason = "rank"
				break
			}

			reason = "reserve"
		}

		plan.Unmet[device.Device] = models.UnmetPreference{ResourceType: device.ResourceType, Reason: reason}
	}

	if requirement.CPUPool == models.CPUPoolPreferDedicated && plan.Rung.Pool == models.CPUPoolShared {
		reason := "capacity"
		for _, p := range considered {
			if freeDedicatedTotal(p.capacity) >= requirement.CPUCount {
				reason = "reserve"
			}
		}

		plan.Unmet[""] = models.UnmetPreference{ResourceType: dbCluster.ResourceTypeCPUDedicated, Reason: reason}
	}
}

// freeDedicatedTotal returns the free dedicated CPUs of the member.
func freeDedicatedTotal(capacity dbCluster.MemberCapacity) int64 {
	return int64(len(capacity.DedicatedFree))
}

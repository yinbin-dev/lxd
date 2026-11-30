package filters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

// defaultDedicatedReserve is the default of resources.cpu.dedicated.reserve.
const defaultDedicatedReserve = 50

// FilterByCapabilities removes each candidate that cannot supply each required device of the instance and its CPUs.
// A preferred device never removes a candidate. ClaimCapability ranks it.
func FilterByCapabilities(ctx context.Context, tx *db.ClusterTx, args *models.PlacementArgs, candidates models.Candidates) (models.Candidates, error) {
	if args.Capability == nil {
		return models.Candidates{}, errors.New("Missing capability requirement")
	}

	requirement := *args.Capability
	groups := requirement.RequiredGroups()
	required := slices.Concat(groups...)

	capacities, err := memberCapacities(ctx, tx, args, candidates.All())
	if err != nil {
		return models.Candidates{}, err
	}

	kept := map[int64]bool{}
	met := map[string]bool{}
	for _, candidate := range candidates.All() {
		capacity := capacities[candidate.ID]
		eligible := devicesFit(required, capacity.Devices, dbCluster.DeviceUnits.Free, nil)
		for _, group := range groups {
			if freeMatchingUnits(capacity, group[0]) >= int64(len(group)) {
				met[dbCluster.ResourceTypeName(group[0].ResourceType)] = true
			}
		}

		ok := cpuEligible(requirement, capacity, dedicatedReserve(candidate))
		if ok {
			met[cpuLabel(requirement)] = true
		}

		if eligible && ok {
			kept[candidate.ID] = true
		}
	}

	if len(kept) == 0 {
		// The label is each requirement that no candidate met alone. When each requirement is met on some member, but
		// no member meets all of them, the label is combination.
		var blocked []string
		for _, group := range groups {
			name := dbCluster.ResourceTypeName(group[0].ResourceType)
			if !met[name] && !slices.Contains(blocked, name) {
				blocked = append(blocked, name)
			}
		}

		if !met[cpuLabel(requirement)] {
			blocked = append(blocked, cpuLabel(requirement))
		}

		if len(blocked) == 0 {
			blocked = []string{"combination"}
		}

		for _, label := range blocked {
			metrics.IncreaseCapabilityCounter(metrics.PlacementCapabilityFailuresTotal, map[string]string{"resource_type": label})
		}

		return models.Candidates{}, &NoCandidatesError{Reason: fmt.Sprintf("No cluster member has the capacity for the capability requirement (%v)", blocked)}
	}

	return candidates.Keep(func(member db.NodeInfo) bool { return kept[member.ID] }), nil
}

// memberCapacities returns the capacity of each member in args.Capacity. It first reads, in one batch, the members
// that args.Capacity does not hold, and adds them to it.
func memberCapacities(ctx context.Context, tx *db.ClusterTx, args *models.PlacementArgs, members []db.NodeInfo) (map[int64]dbCluster.MemberCapacity, error) {
	var missing []int64
	for _, member := range members {
		_, ok := args.Capacity[member.ID]
		if !ok {
			missing = append(missing, member.ID)
		}
	}

	if len(missing) == 0 {
		return args.Capacity, nil
	}

	read, err := dbCluster.GetMembersCapacity(ctx, tx.Tx(), missing)
	if err != nil {
		return nil, err
	}

	if args.Capacity == nil {
		args.Capacity = make(map[int64]dbCluster.MemberCapacity, len(read))
	}

	maps.Copy(args.Capacity, read)
	return args.Capacity, nil
}

// freeMatchingUnits returns the free units of the member that can serve device.
func freeMatchingUnits(capacity dbCluster.MemberCapacity, device models.DeviceRequirement) int64 {
	var free int64
	for _, row := range capacity.Devices {
		if device.Matches(row) {
			free += row.Free()
		}
	}

	return free
}

// devicesFit reports whether each of devices can get its own unit of rows. free gives the free units of a row, and
// node limits the units to one NUMA node when it is not nil.
func devicesFit(devices []models.DeviceRequirement, rows []dbCluster.DeviceUnits, free func(dbCluster.DeviceUnits) int64, node *int64) bool {
	assigned := make([]int, len(devices)) // The index in rows of the unit of each device, or -1.
	for i := range assigned {
		assigned[i] = -1
	}

	taken := make([]int64, len(rows))

	// assign gives device i a free unit of a row, or the unit of a different device that can move to a different row.
	var assign func(i int, visited []bool) bool
	assign = func(i int, visited []bool) bool {
		for r, row := range rows {
			if visited[r] || (node != nil && row.NUMANode != *node) || !devices[i].Matches(row) {
				continue
			}

			visited[r] = true
			if taken[r] < free(row) {
				taken[r]++
				assigned[i] = r
				return true
			}

			for j := range devices {
				if j != i && assigned[j] == r && assign(j, visited) {
					assigned[i] = r
					return true
				}
			}
		}

		return false
	}

	for i := range devices {
		if !assign(i, make([]bool, len(rows))) {
			return false
		}
	}

	return true
}

// cpuLabel returns the resource type name of the CPU requirement, for the failures counter.
func cpuLabel(requirement models.CapabilityRequirement) string {
	if requirement.CPUPool == models.CPUPoolDedicated {
		return dbCluster.ResourceTypeName(dbCluster.ResourceTypeCPUDedicated)
	}

	return dbCluster.ResourceTypeName(dbCluster.ResourceTypeCPUShared)
}

// dedicatedReserve returns resources.cpu.dedicated.reserve of member as a whole percentage.
func dedicatedReserve(member db.NodeInfo) int64 {
	value, err := strconv.ParseInt(member.Config["resources.cpu.dedicated.reserve"], 10, 64)
	if err != nil {
		return defaultDedicatedReserve
	}

	return value
}

// allowedNodes returns the NUMA nodes that CPUs can come from: an explicit limits.cpu.nodes, or each node of the
// member.
func allowedNodes(requirement models.CapabilityRequirement, capacity dbCluster.MemberCapacity) []int64 {
	if len(requirement.RequestedNUMANodes) > 0 {
		return requirement.RequestedNUMANodes
	}

	var nodes []int64
	for _, node := range capacity.CPUNode {
		if !slices.Contains(nodes, node) {
			nodes = append(nodes, node)
		}
	}

	slices.Sort(nodes)
	return nodes
}

// dedicatedAboveReserve reports whether the member keeps its dedicated reserve after the CPU claim of requirement. The
// dedicated CPUs that the instance holds count as its own. Thus, a claim that adds no CPU keeps the reserve. The
// comparison is in whole numbers: (free - count) × 100 >= reserve × total.
func dedicatedAboveReserve(capacity dbCluster.MemberCapacity, requirement models.CapabilityRequirement, reserve int64) bool {
	if requirement.CPUCount <= int64(len(requirement.Held.Dedicated)) {
		return true
	}

	free := int64(len(capacity.DedicatedFree))
	return (free-requirement.CPUCount)*100 >= reserve*capacity.DedicatedTotal
}

// namedCPUsAvailable reports whether the member can give out each CPU of an explicit cpuset: a free dedicated CPU,
// or a shared CPU on a node that still has headroom for the named shared CPUs of that node.
func namedCPUsAvailable(capacity dbCluster.MemberCapacity, cpus []int64) bool {
	sharedPerNode := map[int64]int64{}
	for _, cpu := range cpus {
		switch capacity.CPUPools[cpu] {
		case dbCluster.ResourceTypeCPUDedicated:
			if capacity.CPUHeld[cpu] {
				return false
			}

		case dbCluster.ResourceTypeCPUShared:
			sharedPerNode[capacity.CPUNode[cpu]]++
		default:
			return false
		}
	}

	shared := models.PoolNamed(models.CPUPoolShared)
	for node, count := range sharedPerNode {
		if shared.Free(capacity, node) < count {
			return false
		}
	}

	return true
}

// cpuEligible reports whether the member can supply the CPUs of the requirement. A member without a classification
// cannot supply a CPU count or a cpuset.
func cpuEligible(requirement models.CapabilityRequirement, capacity dbCluster.MemberCapacity, reserve int64) bool {
	if len(requirement.CPUSet) > 0 {
		return capacity.Classified && namedCPUsAvailable(capacity, requirement.CPUSet)
	}

	if requirement.CPUPool == "" || requirement.CPUCount == 0 {
		return true
	}

	if !capacity.Classified {
		return false
	}

	// fits reports whether the allowed nodes have the CPUs of the requirement free in the pool of name.
	fits := func(name string) bool {
		pool := models.PoolNamed(name)
		var free int64
		for _, node := range allowedNodes(requirement, capacity) {
			free += pool.Free(capacity, node)
		}

		return free >= requirement.CPUCount
	}

	switch requirement.CPUPool {
	case models.CPUPoolDedicated:
		return fits(models.CPUPoolDedicated)
	case models.CPUPoolPreferDedicated:
		return (fits(models.CPUPoolDedicated) && dedicatedAboveReserve(capacity, requirement, reserve)) || fits(models.CPUPoolShared)
	default:
		return fits(models.CPUPoolShared)
	}
}

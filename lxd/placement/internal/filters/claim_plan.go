package filters

import (
	"cmp"
	"maps"
	"math"
	"slices"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

// clusterReserve holds the GPU and NIC units of the members that can take instances, for the reserve of preferred
// devices.
type clusterReserve struct {
	units    []dbCluster.DeviceUnits
	reserves map[dbCluster.DeviceFamily]int64 // The reserve of each family, as a whole percentage.
}

// allows reports whether a preferred device can take one more unit when the plan already takes taken, a count of
// units for each inventory row. After the claim, the free matching units of the cluster must stay at the reserve or
// more: (free - taken) × 100 >= reserve × total. The reserve is the reserve of the family of the device.
func (r clusterReserve) allows(device models.DeviceRequirement, taken map[int64]int64) bool {
	family := device.Family()
	if family == nil {
		return false
	}

	reserve := r.reserves[family.ID]

	var total, free, used int64
	for _, row := range r.units {
		if !device.Matches(row) {
			continue
		}

		total += row.Limit()
		free += row.Free()
		used += taken[row.ID]
	}

	return (free-used-1)*100 >= reserve*total
}

// planner selects the units of a claim on one member.
type planner struct {
	requirement models.CapabilityRequirement
	capacity    dbCluster.MemberCapacity
	member      db.NodeInfo
	reserve     clusterReserve
	allowed     []int64
}

// newPlanner returns a planner for member.
func newPlanner(requirement models.CapabilityRequirement, capacity dbCluster.MemberCapacity, member db.NodeInfo, reserve clusterReserve) planner {
	return planner{requirement: requirement, capacity: capacity, member: member, reserve: reserve, allowed: allowedNodes(requirement, capacity)}
}

// cpuSupply returns the CPUs of the claim that node can supply in pool: 0 for a node that the instance cannot use,
// and 0 without a pool.
func (p planner) cpuSupply(pool models.CPUPool, node int64) int64 {
	if pool == nil || !slices.Contains(p.allowed, node) {
		return 0
	}

	return min(p.requirement.CPUCount, pool.Free(p.capacity, node))
}

// nodeOrder returns the allowed nodes with the least NUMA node load first. A tie goes to the lower node.
func (p planner) nodeOrder() []int64 {
	nodes := slices.Clone(p.allowed)
	slices.SortFunc(nodes, func(a int64, b int64) int {
		return cmp.Or(cmp.Compare(p.capacity.NodeLoad[a], p.capacity.NodeLoad[b]), cmp.Compare(a, b))
	})

	return nodes
}

// heldOn returns the CPUs that the instance holds on node, in the two pools.
func (p planner) heldOn(node int64) int64 {
	var count int64
	for _, pool := range models.CPUPools() {
		count += pool.Held(p.requirement.Held, p.capacity, node)
	}

	return count
}

// keptOn returns the CPUs of the instance on node that the plan does not take from pool: the CPUs of an explicit
// cpuset, or the held CPUs when the plan has no pool.
func (p planner) keptOn(pool models.CPUPool, node int64) int64 {
	if len(p.requirement.CPUSet) > 0 {
		var count int64
		for _, cpu := range p.requirement.CPUSet {
			if p.capacity.CPUNode[cpu] == node {
				count++
			}
		}

		return count
	}

	if pool != nil {
		return 0
	}

	return p.heldOn(node)
}

// heldNodeOrder returns the allowed nodes on which the instance holds CPUs of either pool: the node of the
// accelerator of the claim first, then the nodes with the most held CPUs. A tie goes to the lower node.
func (p planner) heldNodeOrder() []int64 {
	var nodes []int64
	for _, node := range p.allowed {
		if p.heldOn(node) > 0 {
			nodes = append(nodes, node)
		}
	}

	held := p.requirement.Held
	slices.SortFunc(nodes, func(a int64, b int64) int {
		if held.N != nil && (a == *held.N) != (b == *held.N) {
			if a == *held.N {
				return -1
			}

			return 1
		}

		return cmp.Or(cmp.Compare(p.heldOn(b), p.heldOn(a)), cmp.Compare(a, b))
	})

	return nodes
}

// unitSelection is the state of the device selection of one plan.
type unitSelection struct {
	free  map[int64]int64 // The free units of each inventory row that the plan did not take.
	taken map[int64]int64 // The units that the plan takes from each inventory row.
	units []models.PlannedUnit
}

// newUnitSelection returns a selection with no units.
func (p planner) newUnitSelection() *unitSelection {
	selection := &unitSelection{free: map[int64]int64{}, taken: map[int64]int64{}}
	for _, row := range p.capacity.Devices {
		selection.free[row.ID] = row.Free()
	}

	return selection
}

// pick takes the best free unit for device that leaves a unit for each device of rest. node limits the units to one
// NUMA node when it is not nil. score orders the NUMA nodes: a higher score is better. It returns the NUMA node of the
// unit, or false when no unit is free.
func (p planner) pick(selection *unitSelection, device models.DeviceRequirement, node *int64, score func(int64) int64, rest []models.DeviceRequirement) (int64, bool) {
	var best *dbCluster.DeviceUnits

	// On a tie, a unit of the parent device with the most free units comes first.
	parentOf := func(row dbCluster.DeviceUnits) string {
		kind, ok := models.KindOf(row.ResourceType)
		if !ok {
			return ""
		}

		return kind.Parent(row)
	}

	freeOnParent := map[string]int64{}
	for _, row := range p.capacity.Devices {
		parent := parentOf(row)
		if parent != "" {
			freeOnParent[parent] += selection.free[row.ID]
		}
	}

	better := func(a dbCluster.DeviceUnits, b dbCluster.DeviceUnits) bool {
		return cmp.Or(
			cmp.Compare(score(b.NUMANode), score(a.NUMANode)),
			cmp.Compare(a.NUMANode, b.NUMANode),
			cmp.Compare(freeOnParent[parentOf(b)], freeOnParent[parentOf(a)]),
			cmp.Compare(a.PCIAddress, b.PCIAddress),
			cmp.Compare(a.GroupKey, b.GroupKey),
		) < 0
	}

	for i := range p.capacity.Devices {
		row := p.capacity.Devices[i]
		if !device.Matches(row) || selection.free[row.ID] <= 0 || (node != nil && row.NUMANode != *node) {
			continue
		}

		if !device.Required && !p.reserve.allows(device, selection.taken) {
			continue
		}

		if len(rest) > 0 && !p.leavesFit(selection, row, rest, node) {
			continue
		}

		if best == nil || better(row, *best) {
			best = &row
		}
	}

	if best == nil {
		return 0, false
	}

	selection.free[best.ID]--
	selection.taken[best.ID]++
	selection.units = append(selection.units, models.PlannedUnit{
		InventoryID:  best.ID,
		ResourceType: best.ResourceType,
		NUMANode:     best.NUMANode,
		Quantity:     1,
		Device:       device.Device,
	})

	return best.NUMANode, true
}

// leavesFit reports whether each device of rest can still get its own unit on node after the plan takes a unit of row.
func (p planner) leavesFit(selection *unitSelection, row dbCluster.DeviceUnits, rest []models.DeviceRequirement, node *int64) bool {
	selection.free[row.ID]--
	defer func() { selection.free[row.ID]++ }()

	return devicesFit(rest, p.capacity.Devices, func(r dbCluster.DeviceUnits) int64 { return selection.free[r.ID] }, node)
}

// devicesOfRung returns the required devices of the requirement in family order, and its preferred devices by
// family.
func (p planner) devicesOfRung() (required []models.DeviceRequirement, preferred map[dbCluster.DeviceFamily][]models.DeviceRequirement) {
	preferred = map[dbCluster.DeviceFamily][]models.DeviceRequirement{}
	for _, device := range p.requirement.Devices {
		family := device.Family()
		switch {
		case device.Required:
			required = append(required, device)
		case family != nil:
			preferred[family.ID] = append(preferred[family.ID], device)
		}
	}

	// The families select in ID order. The devices of a later family prefer the node of the first family.
	slices.SortStableFunc(required, func(a models.DeviceRequirement, b models.DeviceRequirement) int {
		return cmp.Compare(familyOrder(a), familyOrder(b))
	})

	return required, preferred
}

// familyOrder returns the ID of the family of device, and the largest value for a device without a family.
func familyOrder(device models.DeviceRequirement) dbCluster.DeviceFamily {
	family := device.Family()
	if family == nil {
		return math.MaxInt64
	}

	return family.ID
}

// plan returns the claim plan of the member at rung, or nil when the member cannot supply the rung.
func (p planner) plan(rung models.ClaimRung) *models.ClaimPlan {
	if rung.FitsOnOneNode {
		for _, node := range p.oneNodeCandidates(rung) {
			plan := p.planOn(rung, &node)
			if plan != nil {
				return plan
			}
		}

		return nil
	}

	return p.planOn(rung, nil)
}

// oneNodeCandidates returns the NUMA nodes that can hold all CPUs of a one-node plan, with the least load first.
func (p planner) oneNodeCandidates(rung models.ClaimRung) []int64 {
	if len(p.requirement.CPUSet) > 0 {
		nodes := map[int64]bool{}
		for _, cpu := range p.requirement.CPUSet {
			nodes[p.capacity.CPUNode[cpu]] = true
		}

		if len(nodes) != 1 {
			return nil
		}

		return slices.Collect(maps.Keys(nodes))
	}

	if rung.Pool == "" {
		// No CPU request: any node of the member can hold the devices.
		nodes := map[int64]bool{}
		for _, row := range p.capacity.Devices {
			nodes[row.NUMANode] = true
		}

		// The nodes with the most CPUs that the instance keeps come first, then the nodes with the least load.
		out := slices.Sorted(maps.Keys(nodes))
		slices.SortStableFunc(out, func(a int64, b int64) int {
			return cmp.Or(cmp.Compare(p.keptOn(nil, b), p.keptOn(nil, a)), cmp.Compare(p.capacity.NodeLoad[a], p.capacity.NodeLoad[b]))
		})

		return out
	}

	// The held CPUs stay: only the one node that holds all of them can hold the claim alone.
	nodes := p.nodeOrder()
	held := p.heldNodeOrder()
	if len(held) > 1 {
		return nil
	}

	if len(held) == 1 {
		nodes = held
	}

	pool := models.PoolNamed(rung.Pool)
	var out []int64
	for _, node := range nodes {
		if pool != nil && pool.Free(p.capacity, node) >= p.requirement.CPUCount {
			out = append(out, node)
		}
	}

	return out
}

// planOn returns the plan of rung with all units on node, or with units on all allowed nodes when node is nil.
func (p planner) planOn(rung models.ClaimRung, node *int64) *models.ClaimPlan {
	required, preferred := p.devicesOfRung()
	selection := p.newUnitSelection()
	pool := models.PoolNamed(rung.Pool)
	score := func(n int64) int64 { return p.cpuSupply(pool, n) + p.keptOn(pool, n) }

	plan := &models.ClaimPlan{Member: p.member, Rung: rung, Unmet: map[string]models.UnmetPreference{}}

	// unitNodes are the NUMA nodes of the units of each family, in pick order.
	unitNodes := map[dbCluster.DeviceFamily][]int64{}

	// anchorNodes returns the unit nodes of the first family before family that has a unit.
	anchorNodes := func(family *models.UnitFamily) []int64 {
		for _, earlier := range models.UnitFamilies() {
			if family == nil || earlier.ID >= family.ID {
				break
			}

			if len(unitNodes[earlier.ID]) > 0 {
				return unitNodes[earlier.ID]
			}
		}

		return nil
	}

	// The families select in ID order. A required device prefers the node of the first unit of an earlier family.
	requiredGPUNodes := map[int64]bool{}
	for i, device := range required {
		family := device.Family()
		var anchor *int64
		nodes := anchorNodes(family)
		if len(nodes) > 0 {
			anchor = &nodes[0]
		}

		unitNode, ok := p.pick(selection, device, node, p.preferNode(anchor, score), required[i+1:])
		if !ok || family == nil {
			return nil
		}

		unitNodes[family.ID] = append(unitNodes[family.ID], unitNode)
		if family == models.FamilyGPU {
			requiredGPUNodes[unitNode] = true
		}
	}

	// The preferred devices of each family that get a unit at the rung: a unit on the node of an earlier family with
	// the most CPUs of the claim first, then a unit on a node with CPUs of the claim, the node with the most CPUs first,
	// then the device name.
	for _, family := range models.UnitFamilies() {
		var anchor *int64
		nodes := anchorNodes(family)
		if len(nodes) > 0 {
			anchor = bestNode(nodes, score)
		}

		want := rung.Preferred(family, len(preferred[family.ID]))
		got := 0
		for _, device := range preferred[family.ID] {
			if got == want {
				break
			}

			unitNode, ok := p.pick(selection, device, node, p.preferNode(anchor, score), nil)
			if !ok {
				continue
			}

			unitNodes[family.ID] = append(unitNodes[family.ID], unitNode)
			got++
		}

		if got < want {
			return nil
		}
	}

	// N is the node of the first family with a unit that holds the most CPUs of the claim. A tie goes to the lower
	// node.
	for _, family := range models.UnitFamilies() {
		if len(unitNodes[family.ID]) > 0 {
			plan.N = bestNode(unitNodes[family.ID], score)
			break
		}
	}

	if !p.planCPUs(plan, rung, node) {
		return nil
	}

	if plan.N != nil && requiredGPUNodes[*plan.N] {
		plan.GPUNodeCPUs = plan.CPUsOn(*plan.N, p.capacity.CPUNode)
	}

	plan.Units = append(selection.units, plan.Units...)
	plan.CPUCount = p.requirement.CPUCount + int64(len(p.requirement.CPUSet))
	plan.AllowedNodes = p.allowed
	plan.CPUNode = map[int64]int64{}
	for _, cpu := range plan.DedicatedCPUs {
		plan.CPUNode[cpu] = p.capacity.CPUNode[cpu]
	}

	return plan
}

// bestNode returns the node of nodes with the highest score. A tie goes to the lower node.
func bestNode(nodes []int64, score func(int64) int64) *int64 {
	best := nodes[0]
	for _, node := range nodes[1:] {
		if score(node) > score(best) || (score(node) == score(best) && node < best) {
			best = node
		}
	}

	return &best
}

// preferNode returns score with node first, or score when node is nil.
func (p planner) preferNode(node *int64, score func(int64) int64) func(int64) int64 {
	if node == nil {
		return score
	}

	anchor := *node
	return func(n int64) int64 {
		if n == anchor {
			return math.MaxInt64
		}

		return score(n)
	}
}

// planCPUs adds the CPUs of the rung to plan. A plan on one node takes all CPUs from node. A plan without a node
// keeps the held CPUs first, then fills the held nodes, the node of the accelerator, and the other allowed nodes
// with the least load first.
func (p planner) planCPUs(plan *models.ClaimPlan, rung models.ClaimRung, node *int64) bool {
	if len(p.requirement.CPUSet) > 0 {
		return p.planNamedCPUs(plan)
	}

	pool := models.PoolNamed(rung.Pool)
	if pool == nil {
		return true
	}

	order := []int64{}
	if node != nil {
		order = append(order, *node)
	} else {
		order = p.heldNodeOrder()
		if plan.N != nil && slices.Contains(p.allowed, *plan.N) && !slices.Contains(order, *plan.N) {
			order = append(order, *plan.N)
		}

		for _, n := range p.nodeOrder() {
			if !slices.Contains(order, n) {
				order = append(order, n)
			}
		}
	}

	// The held CPUs on each node of the order come first, then the other free CPUs in the order.
	want := p.requirement.CPUCount
	takes := map[int64]int64{}
	for _, n := range p.heldNodeOrder() {
		if slices.Contains(order, n) {
			takes[n] = min(want, pool.Held(p.requirement.Held, p.capacity, n), pool.Free(p.capacity, n))
			want -= takes[n]
		}
	}

	for _, n := range order {
		extra := min(want, pool.Free(p.capacity, n)-takes[n])
		takes[n] += extra
		want -= extra
	}

	if want > 0 {
		return false
	}

	for _, n := range order {
		if takes[n] > 0 {
			pool.Take(plan, p.capacity, n, takes[n], p.requirement.Held)
		}
	}

	return true
}

// planNamedCPUs adds the CPUs of an explicit cpuset to plan: the dedicated CPUs as named units, and the shared CPUs
// as a quantity against their node.
func (p planner) planNamedCPUs(plan *models.ClaimPlan) bool {
	if !namedCPUsAvailable(p.capacity, p.requirement.CPUSet) {
		return false
	}

	shared := map[int64]int64{}
	for _, cpu := range p.requirement.CPUSet {
		if p.capacity.CPUPools[cpu] == dbCluster.ResourceTypeCPUDedicated {
			plan.DedicatedCPUs = append(plan.DedicatedCPUs, cpu)
			continue
		}

		shared[p.capacity.CPUNode[cpu]]++
	}

	sharedPool := models.PoolNamed(models.CPUPoolShared)
	for _, node := range slices.Sorted(maps.Keys(shared)) {
		sharedPool.Take(plan, p.capacity, node, shared[node], models.HeldCPUs{})
	}

	return true
}

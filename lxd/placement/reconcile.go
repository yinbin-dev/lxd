package placement

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/features"
)

// ErrRunningVMPoolChange marks a config change that moves the CPU claim of a running VM to a different pool.
var ErrRunningVMPoolChange = errors.New("Cannot move a running VM to a different CPU pool, stop the instance first")

// ErrCPUsOnNewNUMANode marks a size increase that adds CPUs of an instance on a NUMA node that it does not use.
var ErrCPUsOnNewNUMANode = errors.New("Cannot add CPUs to the instance on a NUMA node that it does not use")

// ReconcileTarget is the instance whose claims ReconcileClaims makes agree with its config.
type ReconcileTarget struct {
	// Member is the member of the instance. It is the only candidate.
	Member db.NodeInfo

	// InstanceID is the ID of the instance row.
	InstanceID int64

	// Type is the type of the instance. The CPU claim of a running VM cannot move to a different pool.
	Type instancetype.Type

	// Requirement is the capability requirement of the new expanded config.
	Requirement *CapabilityRequirement

	// LocalConfig is the local config of the instance, for its volatile.<name>.unmet keys.
	LocalConfig map[string]string

	// Intent is the event that changes the claim.
	Intent Intent
}

// runningVM reports whether the target is a VM that runs during the change.
func (t ReconcileTarget) runningVM() bool {
	return t.Intent.policy().running && t.Type == instancetype.VM
}

// reconciler is one reconciliation of the claims of an instance on its member with the requirement of its config.
type reconciler struct {
	// target is the instance and the requirement of its config.
	target ReconcileTarget

	// policy is the policy of the intent of target.
	policy intentPolicy

	// have is the claim of the instance on its member.
	have dbCluster.InstanceClaim

	// want is the requirement of the config.
	want CapabilityRequirement

	// units are the device rows of the member, by ID, to compare a held unit with its device.
	units map[int64]dbCluster.DeviceUnits

	// cpuRows are the CPUs of the member that a cpuset can name, by CPU.
	cpuRows map[int64]dbCluster.CPURow

	// deficit is the part of want that the claim must get from the member.
	deficit CapabilityRequirement

	// release are the devices whose units the claim releases.
	release []string

	// unmet are the changes to the volatile.<name>.unmet keys: "true" to set a key, and "" to remove it.
	unmet map[string]string

	// keepCPUs is true when the CPU claim stays.
	keepCPUs bool

	// planCPUs is true when the deficit includes the CPU requirement.
	planCPUs bool
}

// ReconcileClaims makes the claims of the instance on its member agree with the requirement of its config. It keeps
// each unit that still serves its device, keeps no unit for a preferred device that has volatile.<name>.unmet,
// releases what the config no longer asks for, and claims the deficit with the rung order of ClaimCapability on the
// member. It keeps the CPU claim when its pool, its count, and the allowed nodes do not change. Otherwise, the new
// plan of the CPU claim keeps the held CPUs first. It returns the changes to the volatile.<name>.unmet keys: "true"
// to set a key, and "" to remove it. It writes nothing when the claims already agree. The error wraps
// ErrNoEligibleCandidate when the member cannot supply a required unit, and ErrCPUsOnNewNUMANode when a CPU increase
// needs a NUMA node that the instance does not use. With IntentProfileChange, the claims keep each unit that they held.
func ReconcileClaims(ctx context.Context, tx *db.ClusterTx, target ReconcileTarget) (map[string]string, error) {
	if !features.IsEnabled(features.CapabilityPlacement) || target.Requirement == nil {
		return nil, nil
	}

	r, err := newReconciler(ctx, tx, target)
	if err != nil {
		return nil, err
	}

	r.matchDevices()
	err = r.matchCPUs()
	if err != nil {
		return nil, err
	}

	if r.agrees() {
		return r.unmet, nil
	}

	// Release first, so that the plan can use the units that the instance gives back.
	err = r.releaseDropped(ctx, tx)
	if err != nil {
		return nil, err
	}

	plan, err := r.planDeficit(ctx, tx)
	if err != nil {
		return nil, err
	}

	err = r.write(ctx, tx, plan)
	if err != nil {
		return nil, err
	}

	return r.unmet, nil
}

// newReconciler returns the reconciler of target, with the claim of the instance and the rows of its member.
func newReconciler(ctx context.Context, tx *db.ClusterTx, target ReconcileTarget) (*reconciler, error) {
	have, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), target.Member.ID, target.InstanceID)
	if err != nil {
		return nil, err
	}

	r := &reconciler{
		target:  target,
		policy:  target.Intent.policy(),
		have:    have,
		want:    *target.Requirement,
		deficit: CapabilityRequirement{RequestedNUMANodes: target.Requirement.RequestedNUMANodes},
		unmet:   map[string]string{},
		cpuRows: map[int64]dbCluster.CPURow{},
	}

	// A plan of the CPU claim keeps the held CPUs first. A plan without CPUs puts the devices near the CPUs that stay.
	r.deficit.Held = heldCPUs(have)

	if len(have.Devices) > 0 {
		rows, err := dbCluster.GetClusterDeviceUnits(ctx, tx.Tx(), []int64{target.Member.ID})
		if err != nil {
			return nil, err
		}

		r.units = make(map[int64]dbCluster.DeviceUnits, len(rows))
		for _, row := range rows {
			r.units[row.ID] = row
		}
	}

	if len(r.want.CPUSet) > 0 {
		cpus, err := dbCluster.GetNodeCPUs(ctx, tx.Tx(), target.Member.ID)
		if err != nil {
			return nil, err
		}

		for _, cpu := range cpus {
			r.cpuRows[cpu.CPU] = cpu
		}
	}

	return r, nil
}

// matchDevices keeps the unit of each device that the unit still serves, and puts each other device in the deficit or
// in the release list. A preferred GPU that keeps its unit goes in the two lists when its group gets a new plan. It also
// removes the volatile.<name>.unmet keys of the devices that the config drops.
func (r *reconciler) matchDevices() {
	wanted := map[string]bool{}
	regroup := r.regroupsGPUs()
	for _, device := range r.want.Devices {
		wanted[device.Device] = true
		_, held := r.have.Devices[device.Device]
		switch {
		case r.heldUnitServes(device) && (!regroup || !isPreferredGPU(device)):
			if r.target.LocalConfig["volatile."+device.Device+".unmet"] != "" {
				r.unmet["volatile."+device.Device+".unmet"] = ""
			}

			continue
		case held && r.policy.keepsHeld:
			continue // The device keeps its unit until the guest applies the new config.
		case held:
			r.release = append(r.release, device.Device)
		case !device.Required && r.target.LocalConfig["volatile."+device.Device+".unmet"] != "":
			continue // A preferred device without a unit gets a new try only at the next move.
		}

		r.deficit.Devices = append(r.deficit.Devices, device)
	}

	for name := range r.have.Devices {
		if !wanted[name] && !r.policy.keepsHeld {
			r.release = append(r.release, name)
		}
	}

	for key := range r.target.LocalConfig {
		name, ok := strings.CutSuffix(strings.TrimPrefix(key, "volatile."), ".unmet")
		if ok && strings.HasPrefix(key, "volatile.") && !wanted[name] {
			r.unmet[key] = ""
		}
	}
}

// heldUnitServes reports whether the instance holds a unit for device that still serves it.
func (r *reconciler) heldUnitServes(device models.DeviceRequirement) bool {
	unit, held := r.have.Devices[device.Device]
	row, known := r.units[unit.InventoryID]
	return held && known && device.Matches(row)
}

// regroupsGPUs reports whether the plan decides again for all preferred GPUs, with the units that they hold. The
// preferred GPUs get a unit together or none at all. Thus, when one of them needs a unit, and the claim can release
// the units of the others, the plan gets them all.
func (r *reconciler) regroupsGPUs() bool {
	if r.policy.running || r.policy.skipsAdded {
		return false
	}

	for _, device := range r.want.Devices {
		if isPreferredGPU(device) && !r.heldUnitServes(device) && r.target.LocalConfig["volatile."+device.Device+".unmet"] == "" {
			return true
		}
	}

	return false
}

// isPreferredGPU reports whether device is a preferred gpu device.
func isPreferredGPU(device models.DeviceRequirement) bool {
	return !device.Required && device.Family() == models.FamilyGPU
}

// matchCPUs keeps the CPU claim when its pool, its count, and its nodes still agree with the requirement. Otherwise,
// it puts the CPU requirement in the deficit, with the held CPUs first.
func (r *reconciler) matchCPUs() error {
	var err error
	r.keepCPUs, err = cpuClaimAgrees(r.have, r.want, r.target.runningVM(), r.cpuRows)
	if err != nil {
		return err
	}

	r.planCPUs = !r.keepCPUs
	if r.policy.skipsAdded {
		r.deficit.Devices = nil
		if !r.keepCPUs {
			r.keepCPUs, r.planCPUs, err = stoppedCPUChange(r.have, r.want, r.cpuRows)
			if err != nil {
				return err
			}
		}
	}

	if r.planCPUs {
		r.deficit.CPUPool = r.want.CPUPool
		r.deficit.CPUCount = r.want.CPUCount
		r.deficit.CPUSet = r.want.CPUSet
	}

	return nil
}

// agrees reports whether the claim already agrees with the requirement, so that the reconciliation writes nothing.
func (r *reconciler) agrees() bool {
	return r.keepCPUs && len(r.deficit.Devices) == 0 && len(r.release) == 0
}

// releaseDropped releases the units of the devices in the release list, and the CPU claim when it does not stay.
func (r *reconciler) releaseDropped(ctx context.Context, tx *db.ClusterTx) error {
	for _, name := range r.release {
		err := dbCluster.ReleaseInstanceDeviceClaim(ctx, tx.Tx(), r.target.InstanceID, r.target.Member.ID, name)
		if err != nil {
			return err
		}
	}

	if r.keepCPUs {
		return nil
	}

	return dbCluster.ReleaseInstanceCPUClaim(ctx, tx.Tx(), r.target.InstanceID, r.target.Member.ID)
}

// planDeficit returns the plan of the deficit on the member, or nil when the claim gets no new unit. It rejects a plan
// that moves the CPU claim of a running VM to a different pool, or that adds a NUMA node to a running instance.
func (r *reconciler) planDeficit(ctx context.Context, tx *db.ClusterTx) (*ClaimPlan, error) {
	if !HasCapabilityDeficit(r.deficit) {
		return nil, nil
	}

	plan, err := PlanClaim(ctx, tx, r.target.Member, Request{Capability: &r.deficit})
	if err != nil && r.policy.noUnitIsFine && errors.Is(err, ErrNoEligibleCandidate) {
		return nil, nil // The CPU claim stays released, and the next start claims again.
	}

	if err != nil {
		return nil, fmt.Errorf("Failed claiming the capability of the instance on member %q: %w", r.target.Member.Name, err)
	}

	if r.target.runningVM() && plan != nil && movesCPUPool(r.have, plan) {
		return nil, ErrRunningVMPoolChange
	}

	if r.policy.running && plan != nil && plan.Rung.Pool != "" && (len(r.have.DedicatedCPUs) > 0 || len(r.have.SharedCPUs) > 0) {
		capacity, err := dbCluster.GetMemberCapacity(ctx, tx.Tx(), r.target.Member.ID)
		if err != nil {
			return nil, err
		}

		err = checkScaleUpNodes(r.have, r.want, plan, capacity)
		if err != nil {
			return nil, err
		}
	}

	return plan, nil
}

// write writes plan, claims again the held CPUs that the claim keeps, and records the unmet devices of plan.
func (r *reconciler) write(ctx context.Context, tx *db.ClusterTx, plan *ClaimPlan) error {
	err := writeClaim(ctx, tx, plan, r.target.InstanceID)
	if err != nil {
		return err
	}

	if r.policy.keepsHeld && !r.keepCPUs {
		err = r.claimDroppedCPUs(ctx, tx, plan)
		if err != nil {
			return err
		}
	}

	if plan != nil {
		for name := range plan.Unmet {
			if name != "" {
				r.unmet["volatile."+name+".unmet"] = "true"
			}
		}
	}

	return nil
}

// stoppedCPUChange returns how the CPU claim in have of a stopped instance follows the CPU requirement in want, which
// the claim does not agree with. keep is true when the claim holds no CPUs, or when want keeps the pool and the nodes of
// the claim, and asks for as many CPUs or more: the next start claims the added CPUs. plan is true when want asks for
// fewer CPUs: a new plan takes them from the held CPUs first. When the two are false, the claim releases its CPUs.
func stoppedCPUChange(have dbCluster.InstanceClaim, want CapabilityRequirement, cpuRows map[int64]dbCluster.CPURow) (keep bool, plan bool, err error) {
	held := models.CPUsOf(have)
	if held == 0 {
		return true, false, nil
	}

	if len(want.CPUSet) > 0 || want.CPUPool == "" || want.CPUCount == 0 {
		return false, false, nil
	}

	atHeld := want
	atHeld.CPUCount = held
	agrees, err := cpuClaimAgrees(have, atHeld, false, cpuRows)
	if err != nil || !agrees {
		return false, false, err
	}

	return want.CPUCount >= held, want.CPUCount < held, nil
}

// claimDroppedCPUs claims again the CPUs of the held claim that plan does not hold: its dedicated CPUs, and its shared
// capacity on each NUMA node above the shared capacity of plan there. The CPU claim then holds the old CPUs and the new
// CPUs together.
func (r *reconciler) claimDroppedCPUs(ctx context.Context, tx *db.ClusterTx, plan *ClaimPlan) error {
	var planDedicated []int64
	planShared := map[int64]int64{}
	if plan != nil {
		planDedicated = plan.DedicatedCPUs
		for _, unit := range plan.Units {
			if unit.ResourceType == dbCluster.ResourceTypeCPUShared {
				planShared[unit.NUMANode] += unit.Quantity
			}
		}
	}

	var dropped []int64
	for _, cpu := range r.have.DedicatedCPUs {
		if !slices.Contains(planDedicated, cpu) {
			dropped = append(dropped, cpu)
		}
	}

	err := dbCluster.ClaimDedicatedCPUs(ctx, tx.Tx(), r.target.Member.ID, r.target.InstanceID, dropped)
	if err != nil {
		return err
	}

	heldShared := map[int64]int64{}
	for _, shared := range r.have.SharedCPUs {
		heldShared[shared.NUMANode] += shared.Count
	}

	if len(heldShared) == 0 {
		return nil
	}

	rows, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), r.target.Member.ID, dbCluster.ResourceTypeCPUShared)
	if err != nil {
		return err
	}

	for _, row := range rows {
		quantity := heldShared[row.NUMANode] - planShared[row.NUMANode]
		if quantity <= 0 {
			continue
		}

		err := dbCluster.ClaimUnits(ctx, tx.Tx(), row.ID, quantity, r.target.InstanceID, "")
		if err != nil {
			return err
		}
	}

	return nil
}

// heldCPUs returns the CPUs of claim, which a new plan of the CPU claim keeps first.
func heldCPUs(claim dbCluster.InstanceClaim) models.HeldCPUs {
	held := models.HeldCPUs{Dedicated: claim.DedicatedCPUs, Shared: map[int64]int64{}}
	for _, shared := range claim.SharedCPUs {
		held.Shared[shared.NUMANode] += shared.Count
	}

	n, ok := claim.N()
	if ok {
		held.N = &n
	}

	return held
}

// movesCPUPool reports whether plan puts the CPU claim of have in a different pool. A claim without CPUs has no pool.
func movesCPUPool(have dbCluster.InstanceClaim, plan *ClaimPlan) bool {
	held := models.PoolOf(have)
	return held != nil && plan.Rung.Pool != "" && held.Name() != plan.Rung.Pool
}

// checkScaleUpNodes returns an error that wraps ErrCPUsOnNewNUMANode when plan increases the CPU count of the claim
// in have, and puts CPUs on a NUMA node that have does not use. It permits the plan in these cases: the new count is
// more than one allowed node can hold in the pool of the plan, the allowed nodes do not include a node of have, or
// the plan changes the pool of a request that is not prefer_dedicated.
func checkScaleUpNodes(have dbCluster.InstanceClaim, want CapabilityRequirement, plan *ClaimPlan, capacity dbCluster.MemberCapacity) error {
	if plan == nil || plan.Rung.Pool == "" {
		return nil
	}

	used := map[int64]bool{}
	for node := range have.DedicatedOnNode {
		used[node] = true
	}

	for _, shared := range have.SharedCPUs {
		used[shared.NUMANode] = true
	}

	heldCount := models.CPUsOf(have)
	if heldCount == 0 || want.CPUCount <= heldCount {
		return nil
	}

	heldPool := models.PoolOf(have)
	if heldPool != nil && plan.Rung.Pool != heldPool.Name() && want.CPUPool != models.CPUPoolPreferDedicated {
		return nil
	}

	for node := range used {
		if !slices.Contains(plan.AllowedNodes, node) {
			return nil
		}
	}

	if want.CPUCount > largestNodeSize(capacity, plan.Rung.Pool, plan.AllowedNodes) {
		return nil
	}

	planned := map[int64]bool{}
	for _, cpu := range plan.DedicatedCPUs {
		planned[capacity.CPUNode[cpu]] = true
	}

	for _, unit := range plan.Units {
		if unit.ResourceType == dbCluster.ResourceTypeCPUShared {
			planned[unit.NUMANode] = true
		}
	}

	var added []int64
	for _, node := range slices.Sorted(maps.Keys(planned)) {
		if !used[node] {
			added = append(added, node)
		}
	}

	if len(added) == 0 {
		return nil
	}

	return fmt.Errorf("%w: the new CPUs need NUMA nodes %v, and the instance uses NUMA nodes %v", ErrCPUsOnNewNUMANode, added, slices.Sorted(maps.Keys(used)))
}

// largestNodeSize returns the most CPUs that one of the allowed nodes can hold in pool: its dedicated CPUs, free and
// held, or the limit of its shared capacity.
func largestNodeSize(capacity dbCluster.MemberCapacity, pool string, allowed []int64) int64 {
	sizes := map[int64]int64{}
	switch pool {
	case CPUPoolDedicated:
		for cpu, cpuPool := range capacity.CPUPools {
			if cpuPool == dbCluster.ResourceTypeCPUDedicated {
				sizes[capacity.CPUNode[cpu]]++
			}
		}

	case CPUPoolShared:
		for _, shared := range capacity.Shared {
			sizes[shared.NUMANode] = shared.Limit
		}
	}

	var largest int64
	for _, node := range allowed {
		largest = max(largest, sizes[node])
	}

	return largest
}

// HasCapabilityDeficit reports whether requirement asks for a device or for CPUs.
func HasCapabilityDeficit(requirement CapabilityRequirement) bool {
	return len(requirement.Devices) > 0 || (requirement.CPUPool != "" && requirement.CPUCount > 0) || len(requirement.CPUSet) > 0
}

// cpuClaimAgrees reports whether the CPU claim in have still serves the CPU requirement of want. cpuRows gives the
// pool and the NUMA node of each CPU of the member. It returns
// ErrRunningVMPoolChange when the claim of a running VM must move to a different pool.
func cpuClaimAgrees(have dbCluster.InstanceClaim, want CapabilityRequirement, runningVM bool, cpuRows map[int64]dbCluster.CPURow) (bool, error) {
	cpus := models.CPUsOf(have)
	var wanted models.CPUPool
	switch {
	case len(want.CPUSet) > 0:
		// A cpuset names its CPUs: the claim agrees when it holds the named dedicated CPUs, and the shared capacity of
		// the named shared CPUs on each NUMA node. A named CPU outside the two pools goes to the planner, which
		// rejects it.
		var dedicated []int64
		wantShared := map[int64]int64{}
		for _, cpu := range want.CPUSet {
			row, ok := cpuRows[cpu]
			switch {
			case ok && row.Pool == dbCluster.ResourceTypeCPUDedicated:
				dedicated = append(dedicated, cpu)
			case ok && row.Pool == dbCluster.ResourceTypeCPUShared:
				wantShared[row.NUMANode]++
			default:
				return false, nil
			}
		}

		haveShared := map[int64]int64{}
		for _, shared := range have.SharedCPUs {
			haveShared[shared.NUMANode] += shared.Count
		}

		slices.Sort(dedicated)
		held := slices.Clone(have.DedicatedCPUs)
		slices.Sort(held)
		if len(haveShared) != len(wantShared) {
			return false, nil
		}

		for node, count := range wantShared {
			if haveShared[node] != count {
				return false, nil
			}
		}

		return slices.Equal(held, dedicated), nil
	case want.CPUPool == "" || want.CPUCount == 0:
		return cpus == 0, nil
	default:
		// prefer_dedicated keeps the pool that it got, while the count does not change.
		wanted = models.PoolFor(want.CPUPool, have)
	}

	// The claim agrees when the wanted pool holds all its CPUs, at the wanted count.
	if wanted != nil && runningVM && cpus > 0 && wanted.Holds(have) == 0 {
		return false, ErrRunningVMPoolChange
	}

	if wanted != nil && (wanted.Holds(have) != want.CPUCount || cpus != want.CPUCount) {
		return false, nil
	}

	for _, pool := range models.CPUPools() {
		if !pool.OnNodes(have, want.RequestedNUMANodes) {
			return false, nil
		}
	}

	return true, nil
}

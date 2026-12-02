package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/device/cdi"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/operationlock"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/lxd/placement/inventory"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/entity"
	"github.com/canonical/lxd/shared/features"
	"github.com/canonical/lxd/shared/logger"
)

// inventorySources returns the sources of the device inventory of the member. storedMIG are the gpu_mig rows of the
// member in the database.
func inventorySources(storedMIG []dbCluster.InventoryRow) []inventory.Source {
	return []inventory.Source{
		inventory.GPUSource{
			ListMIG:   cdi.ListMIGDevices,
			StoredMIG: storedMIG,
		},
		inventory.NICSource{},
	}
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
// cluster database. A failure of one part does not stop the other parts.
func discoverResourceInventory(ctx context.Context, s *state.State) error {
	cpu, err := resources.GetCPU()
	if err != nil {
		return fmt.Errorf("Failed reading the CPUs: %w", err)
	}

	deviceErr := discoverDeviceInventory(ctx, s, numaNodeCount(cpu))

	classification, err := classifyMemberCPUs(ctx, s, cpu)
	if err != nil {
		return errors.Join(deviceErr, fmt.Errorf("Failed classifying the CPUs: %w", err))
	}

	return errors.Join(deviceErr, recordCPUClassificationWarnings(ctx, s, classification))
}

// discoverDeviceInventory writes the GPU and NIC inventory of the local member, and sets lxd_devices_without_numa_node
// for a member with numaNodes NUMA nodes. A failure of the gauge does not stop the write.
func discoverDeviceInventory(ctx context.Context, s *state.State, numaNodes int) error {
	gpus, err := resources.GetGPU()
	if err != nil {
		return fmt.Errorf("Failed reading the GPUs: %w", err)
	}

	network, err := resources.GetNetwork()
	if err != nil {
		return fmt.Errorf("Failed reading the network cards: %w", err)
	}

	counts, err := devicesWithoutNUMANode(gpus, network, numaNodes, resources.PCIDeviceHasNUMANode)
	for deviceType, count := range counts {
		metrics.SetCapabilityGauge(metrics.DevicesWithoutNUMANode, map[string]string{"device_type": deviceType}, float64(count))
	}

	host := inventory.Host{
		GPU:     gpus,
		Network: network,
	}

	return errors.Join(err, writeDeviceInventory(ctx, s, host))
}

// writeDeviceInventory writes the GPU and NIC inventory of host for the local member.
func writeDeviceInventory(ctx context.Context, s *state.State, host inventory.Host) error {
	var storedMIG []dbCluster.InventoryRow
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		storedMIG, err = dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), tx.GetNodeID(), dbCluster.ResourceTypeGPUMIG)
		return err
	})
	if err != nil {
		return err
	}

	rows, err := inventory.Rows(host, inventorySources(storedMIG))
	if err != nil {
		return err
	}

	return s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), tx.GetNodeID(), rows)
	})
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

// localCPUPools returns the CPUs of each pool of the local member, from its nodes_cpus rows. A member without a
// classification has no entries.
func localCPUPools(ctx context.Context, s *state.State) (map[dbCluster.ResourceType][]int64, error) {
	pools := map[dbCluster.ResourceType][]int64{}
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		cpus, err := dbCluster.GetNodeCPUs(ctx, tx.Tx(), tx.GetNodeID())
		if err != nil {
			return err
		}

		for _, cpu := range cpus {
			pools[cpu.Pool] = append(pools[cpu.Pool], cpu.CPU)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return pools, nil
}

// pinDaemon sets the CPU affinity of each thread of the LXD daemon process to cpus. New threads and child processes
// inherit the affinity of the thread that creates them. It fails when each pass over the threads finds a new thread.
func pinDaemon(cpus []int64) error {
	var set unix.CPUSet
	for _, cpu := range cpus {
		set.Set(int(cpu))
	}

	// A thread that an unpinned thread creates during a pass gets the full mask. Thus, read the threads again until a
	// pass finds no new thread. A thread that a pinned thread creates gets the pinned mask.
	pinned := map[int]bool{}
	for range 10 {
		tasks, err := os.ReadDir("/proc/self/task")
		if err != nil {
			return fmt.Errorf("Failed listing the threads of the daemon: %w", err)
		}

		found := false
		for _, task := range tasks {
			tid, err := strconv.Atoi(task.Name())
			if err != nil || pinned[tid] {
				continue
			}

			found = true
			err = unix.SchedSetaffinity(tid, &set)
			if err != nil && !errors.Is(err, unix.ESRCH) {
				return fmt.Errorf("Failed setting the CPU affinity of thread %d: %w", tid, err)
			}

			pinned[tid] = true
		}

		if !found {
			return nil
		}
	}

	return errors.New("Failed pinning the threads of the daemon: each pass found a new thread")
}

// placementHoldChange serializes the changes of the placement hold of this member.
var placementHoldChange struct {
	mu          sync.Mutex
	clearFailed bool // The last change was a clear that failed.
}

// setPlacementHold sets or clears the placement hold of this member. A set operates only with capability placement.
// A clear operates also without it, so that a hold from a run with the preview does not stay. A clear tries again a
// few times, and the minutely task tries again a clear that failed, because a hold that stays keeps the member out of
// placement.
func setPlacementHold(ctx context.Context, s *state.State, hold bool) error {
	placementHoldChange.mu.Lock()
	defer placementHoldChange.mu.Unlock()

	return changePlacementHold(ctx, s, hold)
}

// retryPlacementHoldClear clears the placement hold of this member when the last change of the hold was a clear that
// failed.
func retryPlacementHoldClear(ctx context.Context, s *state.State, _ time.Time) error {
	placementHoldChange.mu.Lock()
	defer placementHoldChange.mu.Unlock()

	if !placementHoldChange.clearFailed {
		return nil
	}

	return changePlacementHold(ctx, s, false)
}

// changePlacementHold sets or clears the placement hold of this member. The caller holds placementHoldChange.mu.
func changePlacementHold(ctx context.Context, s *state.State, hold bool) error {
	if s.DB.Cluster == nil || (hold && !features.IsEnabled(features.CapabilityPlacement)) {
		return nil
	}

	placementHoldChange.clearFailed = false
	attempts := 1
	if !hold {
		attempts = 5
	}

	var err error
	for attempt := range attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}

		err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
			return tx.SetNodePlacementHold(ctx, tx.GetNodeID(), hold)
		})
		if err == nil {
			return nil
		}
	}

	placementHoldChange.clearFailed = !hold
	return fmt.Errorf("Failed setting the placement hold of the member to %v: %w", hold, err)
}

// reconcileLocalInstanceClaims makes the claims of the instances of this member agree with their run state, at daemon
// startup. A running instance gets the claims of its config. An instance that LXD starts again keeps its claims until
// its start. Each other instance keeps its claims on this member with a claim hold, and gets a hold from this time when
// it has none. Without a hold period, it releases its claims. The claims of an instance on other members
// stay for those members, which can examine their own guests. When the member cannot supply a required unit to a
// running instance, LXD records a warning for the instance and keeps it. A running guest whose CPUs do not agree with
// its config keeps its claims, which can hold the CPUs that the guest uses, and gets InstanceCapabilityApplyFailed.
func reconcileLocalInstanceClaims(ctx context.Context, s *state.State, instances []instance.Instance) {
	claimState, err := readLocalClaimState(ctx, s)
	if err != nil {
		logger.Warn("Failed reading the capability claims of this member", logger.Ctx{"err": err})
		return
	}

	evacuated := s.DB.Cluster.LocalNodeIsEvacuated()
	holdOn := placement.NewHoldPolicy(s.GlobalConfig.PlacementClaimExpiry()).On()
	now := time.Now()

	for _, inst := range instances {
		// A start, a stop, or a different change of the instance manages its own claims.
		if inst.IsSnapshot() || operationlock.Get(inst.Project().Name, inst.Name()) != nil {
			continue
		}

		running := inst.IsRunning()
		dueToStart := !evacuated && instanceShouldAutoStart(inst)
		if !running && !claimState.stoppedChanges(inst.ID(), dueToStart, holdOn) {
			continue
		}

		var requirement *placement.CapabilityRequirement
		var liveCPUs int64
		cpusAgree := true
		if running {
			var err error
			requirement, err = placement.DeriveCapabilityRequirement(inst.Type(), inst.ExpandedConfig(), inst.ExpandedDevices())
			if err != nil {
				logger.Warn("Failed deriving the capability requirement", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
				continue
			}

			liveCPUs, cpusAgree, err = guestCPUsAgree(inst, *requirement)
			if err != nil {
				logger.Warn("Failed reading the CPUs of the guest, keeping its claims", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
				continue
			}
		}

		err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
			if !running {
				err := instance.WarningsOf(inst).ClearApplyFailed(ctx, tx)
				if err != nil {
					return err
				}

				if dueToStart {
					return nil
				}

				return keepStoppedInstanceClaims(ctx, tx, int64(inst.ID()), holdOn, now)
			}

			if !cpusAgree {
				claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), tx.GetNodeID(), int64(inst.ID()))
				if err != nil {
					return err
				}

				return instance.WarningsOf(inst).EnsureApplyFailed(ctx, tx, placement.CPUsOf(claim)-liveCPUs, "The guest does not use the CPUs of its config")
			}

			return reconcileRunningLocalInstance(ctx, tx, inst)
		})
		if err == nil {
			continue
		}

		logger.Warn("Failed reconciling the capability claims of an instance", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
		_ = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
			return tx.UpsertWarningLocalNode(ctx, inst.Project().Name, entity.TypeInstance, inst.ID(), warningtype.InstanceCapabilityClaimFailed, err.Error())
		})
	}
}

// keepStoppedInstanceClaims keeps the claims of the stopped instance instanceID on this member with a claim hold in tx,
// or releases them when holdOn is false. A new hold starts at now.
func keepStoppedInstanceClaims(ctx context.Context, tx *db.ClusterTx, instanceID int64, holdOn bool, now time.Time) error {
	claims := instance.ClaimsOf(tx, tx.GetNodeID(), instanceID)
	if holdOn {
		return claims.HoldIfMissing(ctx, now)
	}

	return claims.Release(ctx)
}

// holdUnstartedLocalInstanceClaims keeps with a claim hold the claims of each instance of this member that is stopped
// after the autostart, or releases them without a hold period. It holds the operation lock of each instance that it
// changes.
func holdUnstartedLocalInstanceClaims(ctx context.Context, s *state.State, instances []instance.Instance) {
	claimState, err := readLocalClaimState(ctx, s)
	if err != nil {
		logger.Warn("Failed reading the capability claims of this member", logger.Ctx{"err": err})
		return
	}

	holdOn := placement.NewHoldPolicy(s.GlobalConfig.PlacementClaimExpiry()).On()
	now := time.Now()
	for _, inst := range instances {
		if inst.IsSnapshot() || inst.IsRunning() || !claimState.stoppedChanges(inst.ID(), false, holdOn) {
			continue
		}

		// A start, a stop, or a different change of the instance manages its own claims.
		op, err := operationlock.Create(inst.Project().Name, inst.Name(), operationlock.ActionUpdate, false, false)
		if err != nil {
			continue
		}

		if !inst.IsRunning() {
			err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
				return keepStoppedInstanceClaims(ctx, tx, int64(inst.ID()), holdOn, now)
			})
			if err != nil {
				logger.Warn("Failed holding the capability claims of an instance that did not start", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
			}
		}

		op.Done(nil)
	}
}

// localClaimState is the claims, the claim holds and the InstanceCapabilityApplyFailed warnings of the instances of
// this member.
type localClaimState struct {
	claimed     map[int]bool // The instances with a claim on this member.
	held        map[int]bool // The instances with a claim hold.
	applyFailed map[int]bool // The instances with InstanceCapabilityApplyFailed on this member.
}

// readLocalClaimState reads the localClaimState of this member in one transaction.
func readLocalClaimState(ctx context.Context, s *state.State) (localClaimState, error) {
	claimState := localClaimState{
		claimed:     map[int]bool{},
		held:        map[int]bool{},
		applyFailed: map[int]bool{},
	}

	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		claims, err := dbCluster.GetNodeInstanceClaims(ctx, tx.Tx(), tx.GetNodeID())
		if err != nil {
			return err
		}

		for instanceID, claim := range claims {
			claimState.claimed[int(instanceID)] = !claim.IsEmpty()
		}

		holds, err := dbCluster.GetNodeClaimHolds(ctx, tx.Tx(), tx.GetNodeID())
		if err != nil {
			return err
		}

		for instanceID := range holds {
			claimState.held[int(instanceID)] = true
		}

		localName, err := tx.GetLocalNodeName(ctx)
		if err != nil {
			return err
		}

		typeCode := warningtype.InstanceCapabilityApplyFailed
		warnings, err := dbCluster.GetWarnings(ctx, tx.Tx(), dbCluster.WarningFilter{
			Node:     &localName,
			TypeCode: &typeCode,
		})
		if err != nil {
			return err
		}

		for _, warning := range warnings {
			claimState.applyFailed[warning.EntityID] = true
		}

		return nil
	})
	if err != nil {
		return localClaimState{}, err
	}

	return claimState, nil
}

// stoppedChanges reports whether the startup reconciliation of the stopped instance instanceID writes a change. An
// instance with InstanceCapabilityApplyFailed loses the warning. An instance that is due to start keeps its claims.
// With holdOn, a claim gets a hold and a hold without a claim ends. Without holdOn, the claim and the hold go.
func (l localClaimState) stoppedChanges(instanceID int, dueToStart bool, holdOn bool) bool {
	if l.applyFailed[instanceID] {
		return true
	}

	if dueToStart {
		return false
	}

	if holdOn {
		return l.claimed[instanceID] != l.held[instanceID]
	}

	return l.claimed[instanceID] || l.held[instanceID]
}

// reconcileRunningLocalInstance makes the claims of the running instance inst on this member agree with its config in
// tx, records the changes to its volatile.<name>.unmet keys, and clears its capability warnings.
func reconcileRunningLocalInstance(ctx context.Context, tx *db.ClusterTx, inst instance.Instance) error {
	_, err := instance.ClaimsOf(tx, tx.GetNodeID(), int64(inst.ID())).Reconcile(ctx, instance.ClaimSubject{
		Type:            inst.Type(),
		ExpandedConfig:  inst.ExpandedConfig(),
		ExpandedDevices: inst.ExpandedDevices(),
		LocalConfig:     inst.LocalConfig(),
	}, placement.IntentRunningUpdate)
	if err != nil {
		return err
	}

	return instance.WarningsOf(inst).Clear(ctx, tx)
}

// liveCPUCounter is an instance driver whose running guest holds its own CPU count. A VM is one. The balancer gives a
// container its cpuset from its claim, so a container is not one.
type liveCPUCounter interface {
	LiveCPUCount() (int64, error)
}

// guestCPUsAgree returns the number of CPUs that the running guest of inst uses, and whether that number is the CPU
// count of requirement. An instance without a CPU requirement, or a guest that does not hold its CPU count, agrees.
func guestCPUsAgree(inst instance.Instance, requirement placement.CapabilityRequirement) (int64, bool, error) {
	want := requirementCPUCount(requirement)
	live, ok := inst.(liveCPUCounter)
	if want == 0 || !ok {
		return 0, true, nil
	}

	count, err := live.LiveCPUCount()
	if err != nil {
		return 0, false, err
	}

	return count, count == want, nil
}

// releaseForeignMoveClaims releases the claims on this member of each instance whose row names a different member,
// which a failed or stopped move leaves. It keeps the claims while the InstanceMoveClaim record of the instance is not
// finished, and while a process of the instance runs on this member. Such a process is a guest that runs on a member
// that its row does not name, and the instance gets InstanceMoveIncomplete. Only this member can examine its own
// processes, so no other member releases these claims.
func releaseForeignMoveClaims(ctx context.Context, s *state.State, _ time.Time) error {
	var instanceIDs []int64
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		instanceIDs, err = dbCluster.GetForeignInstanceClaims(ctx, tx.Tx(), tx.GetNodeID())
		return err
	})
	if err != nil {
		return fmt.Errorf("Failed reading the claims that moves left on this member: %w", err)
	}

	for _, instanceID := range instanceIDs {
		err := releaseForeignMoveClaim(ctx, s, int(instanceID))
		if err != nil {
			logger.Warn("Failed releasing the claim that a move left on this member", logger.Ctx{"instanceID": instanceID, "err": err})
		}
	}

	return nil
}

// releaseForeignMoveClaim releases the claims on this member of instance instanceID, whose row names a different
// member, unless its move record is not finished or its guest runs on this member.
func releaseForeignMoveClaim(ctx context.Context, s *state.State, instanceID int) error {
	recordOpen := false
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		recordOpen, err = moveClaims.RecordOpen(ctx, tx, instanceID)
		return err
	})
	if err != nil || recordOpen {
		return err
	}

	inst, err := instance.LoadByID(s, instanceID)
	if err != nil {
		return err
	}

	guestRunsHere := inst.IsRunning()
	return s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		// A move can open a record, or finish into this member, after the reads above. Then the claims belong to
		// that move or to the local instance.
		open, err := moveClaims.RecordOpen(ctx, tx, instanceID)
		if err != nil || open {
			return err
		}

		var rowNodeID int64
		err = tx.Tx().QueryRowContext(ctx, "SELECT node_id FROM instances WHERE id = ?", instanceID).Scan(&rowNodeID)
		if err != nil {
			return err
		}

		if rowNodeID == tx.GetNodeID() {
			return nil
		}

		warnings := instance.WarningsOf(inst)
		if guestRunsHere {
			return warnings.EnsureMoveIncomplete(ctx, tx, fmt.Sprintf("The guest runs on this member, and the instance row names member %q", inst.Location()))
		}

		err = dbCluster.ReleaseInstanceClaimsOnNode(ctx, tx.Tx(), int64(inst.ID()), tx.GetNodeID())
		if err != nil {
			return err
		}

		return warnings.ResolveMoveIncomplete(ctx, tx)
	})
}

// startupClaimSweeps are the jobs that make the claims of this member agree with instances, the instances of this
// member, at daemon startup.
func startupClaimSweeps(instances []instance.Instance) []claimSweep {
	return []claimSweep{
		{
			Label: "local instance claims",
			Run: func(ctx context.Context, s *state.State, _ time.Time) error {
				reconcileLocalInstanceClaims(ctx, s, instances)
				return nil
			},
		},
		{
			Label: "foreign move claims",
			Run:   releaseForeignMoveClaims,
		},
	}
}

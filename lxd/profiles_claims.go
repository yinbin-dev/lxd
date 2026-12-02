package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/drivers"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
	"github.com/canonical/lxd/shared/logger"
)

// claimProfileChange claims in tx the units that the new config req of profile profileName adds to each running
// instance of insts, on the member of the instance, and keeps the units that it drops. Each stopped instance with a
// claim hold releases the units that the change drops. It returns an error that names the first instance that cannot
// apply the change.
func claimProfileChange(ctx context.Context, tx *db.ClusterTx, globalConfig map[string]string, insts map[int]db.InstanceArgs, profileName string, req api.ProfilePut) error {
	if !features.IsEnabled(features.CapabilityPlacement) {
		return nil
	}

	rows := newProfileChangeRows(tx)
	for _, id := range slices.Sorted(maps.Keys(insts)) {
		inst := insts[id]
		if profileChangeKeepsClaim(globalConfig, inst, profileName, req) {
			continue
		}

		running, err := profileInstanceRuns(ctx, rows, globalConfig, inst)
		if err != nil {
			return err
		}

		if !running {
			err = releaseProfileChangeInstance(ctx, rows, globalConfig, inst, profileName, req)
		} else {
			err = claimProfileChangeInstance(ctx, rows, globalConfig, inst, profileName, req)
		}

		if err != nil {
			return fmt.Errorf("Instance %q in project %q cannot apply the profile change: %w", inst.Name, inst.Project, err)
		}
	}

	return nil
}

// profileInstanceRuns reports from rows whether inst runs. The power state RUNNING also stays on an instance that an
// evacuation or a host shutdown stopped. No instance runs on an evacuated member. A stop releases the claim, or holds
// it, so an instance whose config gives a claim runs only while it holds one on its member without a claim hold.
func profileInstanceRuns(ctx context.Context, rows *profileChangeRows, globalConfig map[string]string, inst db.InstanceArgs) (bool, error) {
	if inst.Snapshot {
		return false, nil
	}

	power, err := rows.powerState(ctx, inst.ID)
	if err != nil {
		return false, err
	}

	if power != instance.PowerStateRunning {
		return false, nil
	}

	member, err := rows.member(ctx, inst)
	if err != nil || member.State == db.ClusterMemberStateEvacuated {
		return false, err
	}

	oldConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, inst.Profiles)
	oldDevices := instancetype.ExpandInstanceDevices(inst.Devices.Clone(), inst.Profiles)
	requirement, err := placement.DeriveCapabilityRequirement(inst.Type, oldConfig, oldDevices)
	if err != nil {
		return false, err
	}

	givesClaim := (requirement.CPUPool != "" && requirement.CPUCount > 0) || len(requirement.CPUSet) > 0
	for _, device := range requirement.Devices {
		givesClaim = givesClaim || device.Required
	}

	if !givesClaim {
		return true, nil
	}

	claim, err := rows.claim(ctx, member.ID, int64(inst.ID))
	if err != nil || claim.IsEmpty() {
		return false, err
	}

	held, err := rows.held(ctx, member.ID, int64(inst.ID))
	if err != nil {
		return false, err
	}

	return !held, nil
}

// profileChangeRows reads in the transaction of a profile change the power state of the instances, the members, and
// the claims and the claim holds of each member, each one time.
type profileChangeRows struct {
	tx      *db.ClusterTx
	power   map[int]map[string]string
	members map[string]db.NodeInfo
	claims  map[int64]map[int64]dbCluster.InstanceClaim
	holds   map[int64]map[int64]time.Time
}

// newProfileChangeRows returns the profileChangeRows of tx.
func newProfileChangeRows(tx *db.ClusterTx) *profileChangeRows {
	return &profileChangeRows{
		tx:     tx,
		claims: map[int64]map[int64]dbCluster.InstanceClaim{},
		holds:  map[int64]map[int64]time.Time{},
	}
}

// powerState returns the volatile.last_state.power of instance instanceID.
func (r *profileChangeRows) powerState(ctx context.Context, instanceID int) (string, error) {
	key := "volatile.last_state.power"
	if r.power == nil {
		power, err := dbCluster.GetConfig(ctx, r.tx.Tx(), "instance", dbCluster.ConfigFilter{Key: &key})
		if err != nil {
			return "", err
		}

		r.power = power
	}

	return r.power[instanceID][key], nil
}

// member returns the member of inst. An instance without a member is on the local member.
func (r *profileChangeRows) member(ctx context.Context, inst db.InstanceArgs) (db.NodeInfo, error) {
	if r.members == nil {
		nodes, err := r.tx.GetNodes(ctx)
		if err != nil {
			return db.NodeInfo{}, err
		}

		r.members = make(map[string]db.NodeInfo, len(nodes)+1)
		for _, node := range nodes {
			r.members[node.Name] = node
			if node.ID == r.tx.GetNodeID() {
				r.members[""] = node
			}
		}
	}

	member, ok := r.members[inst.Node]
	if !ok {
		return db.NodeInfo{}, api.StatusErrorf(http.StatusNotFound, "Cluster member %q not found", inst.Node)
	}

	return member, nil
}

// claim returns the claim of instance instanceID on member memberID.
func (r *profileChangeRows) claim(ctx context.Context, memberID int64, instanceID int64) (dbCluster.InstanceClaim, error) {
	claims, ok := r.claims[memberID]
	if !ok {
		var err error
		claims, err = dbCluster.GetNodeInstanceClaims(ctx, r.tx.Tx(), memberID)
		if err != nil {
			return dbCluster.InstanceClaim{}, err
		}

		r.claims[memberID] = claims
	}

	return claims[instanceID], nil
}

// held reports whether instance instanceID on member memberID has a claim hold.
func (r *profileChangeRows) held(ctx context.Context, memberID int64, instanceID int64) (bool, error) {
	holds, ok := r.holds[memberID]
	if !ok {
		var err error
		holds, err = dbCluster.GetNodeClaimHolds(ctx, r.tx.Tx(), memberID)
		if err != nil {
			return false, err
		}

		r.holds[memberID] = holds
	}

	_, held := holds[instanceID]
	return held, nil
}

// claimProfileChangeInstance claims in tx the units that the new config req of profile profileName adds to the running
// instance inst.
func claimProfileChangeInstance(ctx context.Context, rows *profileChangeRows, globalConfig map[string]string, inst db.InstanceArgs, profileName string, req api.ProfilePut) error {
	newProfiles := profilesWithChange(inst.Profiles, profileName, req)
	oldConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, inst.Profiles)
	newConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, newProfiles)
	oldDevices := instancetype.ExpandInstanceDevices(inst.Devices.Clone(), inst.Profiles)
	newDevices := instancetype.ExpandInstanceDevices(inst.Devices.Clone(), newProfiles)

	err := checkNewDeviceUnits(inst.Type, oldDevices, newDevices)
	if err != nil {
		return err
	}

	if inst.Type == instancetype.VM {
		err := drivers.CheckLiveVMCPUChange(oldConfig, newConfig)
		if err != nil {
			return err
		}
	}

	member, err := rows.member(ctx, inst)
	if err != nil {
		return err
	}

	_, err = instance.ClaimsOn(rows.tx, member, int64(inst.ID)).Reconcile(ctx, instance.ClaimSubject{
		Type:            inst.Type,
		ExpandedConfig:  newConfig,
		ExpandedDevices: newDevices,
		LocalConfig:     inst.Config,
	}, placement.IntentProfileChange)
	return err
}

// releaseProfileChangeInstance releases in tx the units that the new config req of profile profileName drops from the
// stopped instance inst, when inst has a claim hold. The next start claims the units that the change adds.
func releaseProfileChangeInstance(ctx context.Context, rows *profileChangeRows, globalConfig map[string]string, inst db.InstanceArgs, profileName string, req api.ProfilePut) error {
	if inst.Snapshot {
		return nil
	}

	member, err := rows.member(ctx, inst)
	if err != nil {
		return err
	}

	held, err := rows.held(ctx, member.ID, int64(inst.ID))
	if err != nil || !held {
		return err
	}

	newProfiles := profilesWithChange(inst.Profiles, profileName, req)
	_, err = instance.ClaimsOn(rows.tx, member, int64(inst.ID)).Reconcile(ctx, instance.ClaimSubject{
		Type:            inst.Type,
		ExpandedConfig:  instancetype.ExpandInstanceConfig(globalConfig, inst.Config, newProfiles),
		ExpandedDevices: instancetype.ExpandInstanceDevices(inst.Devices.Clone(), newProfiles),
		LocalConfig:     inst.Config,
	}, placement.IntentStoppedUpdate)
	return err
}

// cpuKeys are the instance config keys that set the CPU claim of an instance.
var cpuKeys = []string{"limits.cpu", "limits.cpu.pool", "limits.cpu.nodes"}

// recordProfileApplyFailure records InstanceCapabilityApplyFailed in tx for the running instance inst, when its Update
// failed with cause after a profile change to newProfiles that changed its CPU keys. The guest keeps the CPUs of its
// old config, so the gauge shows the CPUs of the claim above that count.
func recordProfileApplyFailure(ctx context.Context, tx *db.ClusterTx, globalConfig map[string]string, inst db.InstanceArgs, newProfiles []api.Profile, cause error) error {
	if !features.IsEnabled(features.CapabilityPlacement) || inst.Config["volatile.last_state.power"] != instance.PowerStateRunning {
		return nil
	}

	oldConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, inst.Profiles)
	newConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, newProfiles)
	changed := false
	for _, key := range cpuKeys {
		if oldConfig[key] != newConfig[key] {
			changed = true
		}
	}

	if !changed {
		return nil
	}

	oldRequirement, err := placement.DeriveCapabilityRequirement(inst.Type, oldConfig, nil)
	if err != nil {
		return err
	}

	claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), tx.GetNodeID(), int64(inst.ID))
	if err != nil {
		return err
	}

	warnings := instance.CapabilityWarnings{
		Project: inst.Project,
		Name:    inst.Name,
		Type:    inst.Type,
		ID:      inst.ID,
	}

	return warnings.RecordApplyFailed(ctx, tx, placement.CPUsOf(claim)-requirementCPUCount(*oldRequirement), cause.Error())
}

// recordProfileApplyFailureLogged runs recordProfileApplyFailure in its own transaction, and logs a failure.
func recordProfileApplyFailureLogged(ctx context.Context, s *state.State, inst db.InstanceArgs, newProfiles []api.Profile, cause error) {
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return recordProfileApplyFailure(ctx, tx, s.GlobalConfig.Dump(), inst, newProfiles, cause)
	})
	if err != nil {
		logger.Warn("Failed recording the failed CPU change of an instance", logger.Ctx{"project": inst.Project, "instance": inst.Name, "err": err})
	}
}

// requirementCPUCount returns the number of CPUs that requirement asks for: the size of its cpuset, else its count.
func requirementCPUCount(requirement placement.CapabilityRequirement) int64 {
	if len(requirement.CPUSet) > 0 {
		return int64(len(requirement.CPUSet))
	}

	return requirement.CPUCount
}

// profilesWithChange returns a copy of profiles where profile profileName has the config and the devices of req.
func profilesWithChange(profiles []api.Profile, profileName string, req api.ProfilePut) []api.Profile {
	newProfiles := slices.Clone(profiles)
	for i := range newProfiles {
		if newProfiles[i].Name == profileName {
			newProfiles[i].Config = req.Config
			newProfiles[i].Devices = req.Devices
		}
	}

	return newProfiles
}

// checkNewDeviceUnits returns an error when newDevices has a gpu device or an accelerated nic device that oldDevices
// does not have, or whose capability requirement changes. Such a device needs a new placement unit, and a running
// instance cannot take a new unit.
func checkNewDeviceUnits(instanceType instancetype.Type, oldDevices deviceConfig.Devices, newDevices deviceConfig.Devices) error {
	for _, name := range slices.Sorted(maps.Keys(newDevices)) {
		newRequirement, err := placement.DeriveCapabilityRequirement(instanceType, map[string]string{}, deviceConfig.Devices{name: newDevices[name]})
		if err != nil {
			return err
		}

		if len(newRequirement.Devices) == 0 {
			continue
		}

		oldDevice, ok := oldDevices[name]
		if ok {
			oldRequirement, err := placement.DeriveCapabilityRequirement(instanceType, map[string]string{}, deviceConfig.Devices{name: oldDevice})
			if err != nil {
				return err
			}

			if reflect.DeepEqual(oldRequirement.Devices, newRequirement.Devices) {
				continue
			}
		}

		return api.StatusErrorf(http.StatusBadRequest, "Device %q cannot be added to a running instance with capability placement, stop the instance first", name)
	}

	return nil
}

// profileChangeKeepsClaim reports whether the new config req of profile profileName keeps the capability requirement
// of inst, and a running VM can apply the change. The claim of such an instance does not change.
func profileChangeKeepsClaim(globalConfig map[string]string, inst db.InstanceArgs, profileName string, req api.ProfilePut) bool {
	newProfiles := profilesWithChange(inst.Profiles, profileName, req)
	oldConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, inst.Profiles)
	newConfig := instancetype.ExpandInstanceConfig(globalConfig, inst.Config, newProfiles)
	if inst.Type == instancetype.VM && drivers.CheckLiveVMCPUChange(oldConfig, newConfig) != nil {
		return false
	}

	oldRequirement, err := placement.DeriveCapabilityRequirement(inst.Type, oldConfig, instancetype.ExpandInstanceDevices(inst.Devices.Clone(), inst.Profiles))
	if err != nil {
		return false
	}

	newRequirement, err := placement.DeriveCapabilityRequirement(inst.Type, newConfig, instancetype.ExpandInstanceDevices(inst.Devices.Clone(), newProfiles))
	if err != nil {
		return false
	}

	return reflect.DeepEqual(oldRequirement, newRequirement)
}

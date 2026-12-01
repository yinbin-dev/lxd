package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"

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
// instance of insts, on the member of the instance, and keeps the units that it drops. It returns an error that names
// the first instance that cannot apply the change while it runs.
func claimProfileChange(ctx context.Context, tx *db.ClusterTx, globalConfig map[string]string, insts map[int]db.InstanceArgs, profileName string, req api.ProfilePut) error {
	if !features.IsEnabled(features.CapabilityPlacement) {
		return nil
	}

	for _, id := range slices.Sorted(maps.Keys(insts)) {
		inst := insts[id]
		if profileChangeKeepsClaim(globalConfig, inst, profileName, req) {
			continue
		}

		running, err := profileInstanceRuns(ctx, tx, globalConfig, inst)
		if err != nil {
			return err
		}

		if !running {
			continue // The next start of the instance uses the new config.
		}

		err = claimProfileChangeInstance(ctx, tx, globalConfig, inst, profileName, req)
		if err != nil {
			return fmt.Errorf("Instance %q in project %q cannot apply the profile change: %w", inst.Name, inst.Project, err)
		}
	}

	return nil
}

// profileInstanceRuns reports in tx whether inst runs. The power state RUNNING also stays on an instance that an
// evacuation or a host shutdown stopped. A stop releases the claim, so an instance whose config gives a claim runs only
// while it holds one on its member.
func profileInstanceRuns(ctx context.Context, tx *db.ClusterTx, globalConfig map[string]string, inst db.InstanceArgs) (bool, error) {
	if inst.Snapshot {
		return false, nil
	}

	config, err := dbCluster.GetInstanceConfig(ctx, tx.Tx(), inst.ID)
	if err != nil {
		return false, err
	}

	if config["volatile.last_state.power"] != instance.PowerStateRunning {
		return false, nil
	}

	member, err := profileInstanceMember(ctx, tx, inst)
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

	claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, int64(inst.ID))
	if err != nil {
		return false, err
	}

	return !claim.IsEmpty(), nil
}

// profileInstanceMember returns the member of inst.
func profileInstanceMember(ctx context.Context, tx *db.ClusterTx, inst db.InstanceArgs) (db.NodeInfo, error) {
	if inst.Node == "" {
		return tx.GetNodeByID(ctx, tx.GetNodeID())
	}

	return tx.GetNodeByName(ctx, inst.Node)
}

// claimProfileChangeInstance claims in tx the units that the new config req of profile profileName adds to the running
// instance inst.
func claimProfileChangeInstance(ctx context.Context, tx *db.ClusterTx, globalConfig map[string]string, inst db.InstanceArgs, profileName string, req api.ProfilePut) error {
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

	requirement, err := placement.DeriveCapabilityRequirement(inst.Type, newConfig, newDevices)
	if err != nil {
		return err
	}

	member, err := profileInstanceMember(ctx, tx, inst)
	if err != nil {
		return err
	}

	changes, err := placement.ReconcileClaims(ctx, tx, placement.ReconcileTarget{
		Member:      member,
		InstanceID:  int64(inst.ID),
		Requirement: requirement,
		LocalConfig: inst.Config,
		RunningVM:   inst.Type == instancetype.VM,
		Running:     true,
		ClaimOnly:   true,
	})
	if errors.Is(err, placement.ErrNoEligibleCandidate) {
		return api.StatusErrorf(http.StatusConflict, "%v", err)
	}

	if errors.Is(err, placement.ErrRunningVMPoolChange) || errors.Is(err, placement.ErrCPUsOnNewNUMANode) {
		return api.StatusErrorf(http.StatusBadRequest, "%v", err)
	}

	if err != nil {
		return err
	}

	if len(changes) == 0 {
		return nil
	}

	return tx.UpdateInstanceConfig(inst.ID, changes)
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

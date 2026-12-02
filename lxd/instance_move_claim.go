package main

import (
	"github.com/canonical/lxd/lxd/db"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
)

// moveTargetRequirement returns the capability requirement of an instance after a move. targetArgs are the target
// arguments of the move, which carry the changes of the request and the profiles of the target project. Without
// target arguments, the instance keeps its expanded config and devices.
func moveTargetRequirement(instanceType instancetype.Type, expandedConfig map[string]string, expandedDevices deviceConfig.Devices, globalConfig map[string]string, targetArgs *db.InstanceArgs) (*placement.CapabilityRequirement, error) {
	if targetArgs == nil {
		return placement.DeriveCapabilityRequirement(instanceType, expandedConfig, expandedDevices)
	}

	targetConfig := instancetype.ExpandInstanceConfig(globalConfig, targetArgs.Config, targetArgs.Profiles)
	targetDevices := instancetype.ExpandInstanceDevices(targetArgs.Devices.Clone(), targetArgs.Profiles)
	return placement.DeriveCapabilityRequirement(instanceType, targetConfig, targetDevices)
}

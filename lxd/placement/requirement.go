package placement

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/shared/validate"
)

// DeriveCapabilityRequirement returns the capability requirement of an instance from its expanded config and its
// expanded devices: one device requirement for each gpu device and each accelerated nic device, and the CPU
// requirement from limits.cpu, limits.cpu.pool, and limits.cpu.nodes. A container without limits.cpu has no CPU
// requirement. A VM without limits.cpu has 1 shared CPU.
func DeriveCapabilityRequirement(instanceType instancetype.Type, config map[string]string, devices deviceConfig.Devices) (*CapabilityRequirement, error) {
	requirement := &CapabilityRequirement{}

	for _, name := range slices.Sorted(maps.Keys(devices)) {
		for _, kind := range models.UnitKinds() {
			device, ok, err := kind.Requirement(name, devices[name])
			if err != nil {
				return nil, fmt.Errorf("Device %q: %w", name, err)
			}

			if ok {
				requirement.Devices = append(requirement.Devices, device)
				break
			}
		}
	}

	err := setCPURequirement(requirement, instanceType, config)
	if err != nil {
		return nil, err
	}

	return requirement, nil
}

// setCPURequirement sets the CPU part of requirement from limits.cpu, limits.cpu.pool, and limits.cpu.nodes.
func setCPURequirement(requirement *CapabilityRequirement, instanceType instancetype.Type, config map[string]string) error {
	if config["limits.cpu.nodes"] != "" {
		nodes, err := resources.ParseNumaNodeSet(config["limits.cpu.nodes"])
		if err != nil {
			return err
		}

		requirement.RequestedNUMANodes = nodes
	}

	limit := config["limits.cpu"]
	if limit == "" {
		if instanceType != instancetype.VM {
			return nil
		}

		limit = instancetype.DefaultVMCPULimit()
	}

	if validate.IsStaticCPUPinning(limit) == nil {
		cpus, err := resources.ParseCpuset(limit)
		if err != nil {
			return err
		}

		requirement.CPUSet = cpus
		return nil
	}

	count, err := strconv.ParseInt(limit, 10, 64)
	if err != nil {
		return fmt.Errorf("Invalid \"limits.cpu\": %w", err)
	}

	requirement.CPUCount = count
	requirement.CPUPool = config["limits.cpu.pool"]
	if requirement.CPUPool == "" {
		requirement.CPUPool = CPUPoolShared
	}

	return nil
}

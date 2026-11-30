package models

import (
	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// CPU pools that an instance can request with limits.cpu.pool.
const (
	CPUPoolShared          = "shared"
	CPUPoolDedicated       = "dedicated"
	CPUPoolPreferDedicated = "prefer_dedicated"
)

// DeviceRequirement is the unit that one gpu device or one accelerated nic device asks for.
type DeviceRequirement struct {
	Device       string                 // The name of the device.
	ResourceType dbCluster.ResourceType // gpu_mig, gpu_physical, gpu_sriov, or nic_accel.
	MIGUUID      string                 // From the mig.uuid of a gpu_mig device, or from a CDI id. "" if not set.
	MIGGI        int64                  // From mig.gi of a gpu_mig device. -1 when not set.
	MIGCI        int64                  // From mig.ci of a gpu_mig device. -1 when not set.
	ParentPCI    string                 // From the pci of a gpu_mig device, the parent GPU of mig.gi and mig.ci. "" if not set.
	VendorID     string                 // From the vendorid of a gpu device. "" if not set.
	ProductID    string                 // From the productid of a gpu device. "" if not set.
	Required     bool                   // False when the device sets required=false.
}

// Family returns the family of the kind of the device, and nil when the resource type of the device is not a kind.
func (d DeviceRequirement) Family() *UnitFamily {
	kind, ok := KindOf(d.ResourceType)
	if !ok {
		return nil
	}

	return kind.Family()
}

// Matches reports whether a unit of row can serve the device.
func (d DeviceRequirement) Matches(row dbCluster.DeviceUnits) bool {
	kind, ok := KindOf(d.ResourceType)
	if !ok || row.ResourceType != d.ResourceType {
		return false
	}

	if d.VendorID != "" && row.Vendor != d.VendorID {
		return false
	}

	if d.ProductID != "" && row.Product != d.ProductID {
		return false
	}

	return kind.Matches(d, row)
}

// filterKey returns a value that is equal for two devices that match the same units.
func (d DeviceRequirement) filterKey() DeviceRequirement {
	d.Device = ""
	d.Required = false
	return d
}

// CapabilityRequirement is the capability that the devices and limits of an instance make necessary.
type CapabilityRequirement struct {
	// Devices has one requirement for each gpu device, and for each nic device with acceleration set to sriov or
	// vdpa, in device name order.
	Devices []DeviceRequirement

	// RequestedNUMANodes comes from an explicit limits.cpu.nodes. It limits the nodes that CPUs can come from.
	RequestedNUMANodes []int64

	// CPUPool is shared, dedicated, or prefer_dedicated when limits.cpu is a count, and "" when limits.cpu is a
	// cpuset or is not set.
	CPUPool string

	// CPUCount is limits.cpu when it is a count, and 0 if not.
	CPUCount int64

	// CPUSet is limits.cpu when it is a cpuset, and nil if not.
	CPUSet []int64

	// Held is the CPUs that the instance holds on the member. A plan of the CPU claim keeps them first, and a plan
	// without CPUs puts the devices near them.
	Held HeldCPUs
}

// HeldCPUs are the CPUs of the claim of an instance on its member before a change of the claim.
type HeldCPUs struct {
	Dedicated []int64         // The dedicated CPUs.
	Shared    map[int64]int64 // The shared capacity on each NUMA node.
	N         *int64          // The NUMA node of the accelerator of the claim, or nil.
}

// RequiredGroups returns the required devices in groups of devices that match the same units.
func (r CapabilityRequirement) RequiredGroups() [][]DeviceRequirement {
	index := map[DeviceRequirement]int{}
	var groups [][]DeviceRequirement
	for _, device := range r.Devices {
		if !device.Required {
			continue
		}

		key := device.filterKey()
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, nil)
		}

		groups[i] = append(groups[i], device)
	}

	return groups
}

// HasGPU reports whether the instance has a gpu device.
func (r CapabilityRequirement) HasGPU() bool {
	for _, device := range r.Devices {
		if device.Family() == FamilyGPU {
			return true
		}
	}

	return false
}

// ClaimRung is one rung of ClaimCapability: the pool that the CPUs come from, if all the claimed units fit on one
// allowed NUMA node, and the preferred devices that get a unit.
type ClaimRung struct {
	Pool          string // "dedicated", "shared", or "" for an explicit cpuset or no CPU request.
	FitsOnOneNode bool
	NICs          int  // The number of preferred accelerated nic devices that get a unit.
	GPUs          bool // True when all preferred gpu devices get a unit, false when none do.
}

// Preferred returns the number of the count preferred devices of family that get a unit at the rung.
func (r ClaimRung) Preferred(family *UnitFamily, count int) int {
	switch {
	case family == FamilyGPU && r.GPUs:
		return count
	case family == FamilyNIC:
		return r.NICs
	}

	return 0
}

// PlannedUnit is one unit of a claim plan: an inventory row, the quantity, and the device.
type PlannedUnit struct {
	InventoryID  int64
	ResourceType dbCluster.ResourceType
	NUMANode     int64
	Quantity     int64
	Device       string // "" for shared CPU capacity.
}

// UnmetPreference is a preference that the claim plan does not supply.
type UnmetPreference struct {
	ResourceType dbCluster.ResourceType // The unit that the instance did not get.
	Reason       string                 // reserve, rank, or capacity.
}

// ClaimPlan holds the units that ClaimCapability selected on one member. WriteClaim writes it with the ID of the
// instance, in the transaction that writes the instance row.
type ClaimPlan struct {
	Member        db.NodeInfo
	Rung          ClaimRung
	Units         []PlannedUnit
	DedicatedCPUs []int64                    // The CPUs for the guarded update of nodes_cpus.
	Unmet         map[string]UnmetPreference // The preferences that get no unit, by device name. "" is a prefer_dedicated pool.
	GPUNodeCPUs   int64                      // The CPUs of the claim on N, when N is the node of a required gpu device.
	N             *int64                     // The NUMA node of the accelerator that comes first, or nil.

	// CPUCount is the number of CPUs of the claim, and AllowedNodes the NUMA nodes that they can come from.
	// CPUNode gives the NUMA node of each dedicated CPU of the plan.
	CPUCount     int64
	AllowedNodes []int64
	CPUNode      map[int64]int64
}

// CPUsOn returns the CPUs of the plan on NUMA node: its dedicated CPUs there, and its shared capacity there.
// cpuNode gives the NUMA node of each CPU.
func (p *ClaimPlan) CPUsOn(node int64, cpuNode map[int64]int64) int64 {
	var count int64
	for _, cpu := range p.DedicatedCPUs {
		if cpuNode[cpu] == node {
			count++
		}
	}

	for _, unit := range p.Units {
		if unit.ResourceType == dbCluster.ResourceTypeCPUShared && unit.NUMANode == node {
			count += unit.Quantity
		}
	}

	return count
}

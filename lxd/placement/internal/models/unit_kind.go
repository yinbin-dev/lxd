package models

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	clusterConfig "github.com/canonical/lxd/lxd/cluster/config"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/device/pci"
	"github.com/canonical/lxd/shared"
)

// LadderShape is how the rungs of a claim give up the preferred devices of a family.
type LadderShape int

const (
	// LadderAllOrNone gives a unit to all preferred devices of the family, or to none.
	LadderAllOrNone LadderShape = iota

	// LadderCountDown gives a unit to one preferred device less at each rung.
	LadderCountDown
)

// Steps returns the numbers of preferred devices that get a unit at the rungs of the shape, best first, for count
// preferred devices.
func (s LadderShape) Steps(count int) []int {
	if s == LadderAllOrNone && count > 0 {
		return []int{count, 0}
	}

	if s == LadderAllOrNone {
		return []int{0}
	}

	steps := make([]int, 0, count+1)
	for n := count; n >= 0; n-- {
		steps = append(steps, n)
	}

	return steps
}

// UnitFamily is the placement policy that the device kinds of one family share.
type UnitFamily struct {
	// ID is the family of the resource types in the database. The families select their units in ID order. The
	// first family with a unit gives the accelerator NUMA node of the claim, and the units of the later families
	// prefer its node.
	ID dbCluster.DeviceFamily

	// Reserve returns the server config value of the reserve of the units of the family for required devices, as a
	// whole percentage.
	Reserve func(config *clusterConfig.Config) int64

	// Ladder is how the rungs give up the preferred devices of the family.
	Ladder LadderShape
}

var (
	// FamilyGPU is the family of the GPU kinds.
	FamilyGPU = &UnitFamily{
		ID:      dbCluster.DeviceFamilyGPU,
		Reserve: (*clusterConfig.Config).PlacementGPUReserve,
		Ladder:  LadderAllOrNone,
	}

	// FamilyNIC is the family of the accelerated NIC kind.
	FamilyNIC = &UnitFamily{
		ID:      dbCluster.DeviceFamilyNIC,
		Reserve: (*clusterConfig.Config).PlacementNICReserve,
		Ladder:  LadderCountDown,
	}
)

// UnitFamilies returns the device families in ID order.
func UnitFamilies() []*UnitFamily {
	return []*UnitFamily{FamilyGPU, FamilyNIC}
}

// UnitKind is one resource type of device units that placement tracks.
type UnitKind interface {
	// ResourceType returns the resource type of the units of the kind.
	ResourceType() dbCluster.ResourceType

	// Family returns the family of the kind.
	Family() *UnitFamily

	// Requirement returns the requirement of the device name, and false when the device asks for no unit of the
	// kind.
	Requirement(name string, device deviceConfig.Device) (DeviceRequirement, bool, error)

	// Matches reports whether a unit of row serves want, after the checks of the resource type, the vendor and the
	// product.
	Matches(want DeviceRequirement, row dbCluster.DeviceUnits) bool

	// Whole reports whether a unit of the kind is a whole GPU or a GPU VF. A request without a GPU prefers a member
	// where no such unit is free.
	Whole() bool

	// Parent returns the PCI address of the device that holds the unit of row, and "" for a kind whose rows do not
	// name that device.
	Parent(row dbCluster.DeviceUnits) string
}

// UnitKinds returns the device kinds that placement tracks.
func UnitKinds() []UnitKind {
	return []UnitKind{gpuPhysical{}, gpuSRIOV{}, gpuMIG{}, nicAccel{}}
}

// KindOf returns the kind of resourceType, and false when resourceType is not a device kind.
func KindOf(resourceType dbCluster.ResourceType) (UnitKind, bool) {
	for _, kind := range UnitKinds() {
		if kind.ResourceType() == resourceType {
			return kind, true
		}
	}

	return nil, false
}

// newDeviceRequirement returns the requirement of the device name for a unit of resourceType, without a selector.
func newDeviceRequirement(name string, resourceType dbCluster.ResourceType, device deviceConfig.Device) DeviceRequirement {
	return DeviceRequirement{
		Device:       name,
		ResourceType: resourceType,
		MIGGI:        -1,
		MIGCI:        -1,
		Required:     shared.IsTrueOrEmpty(device["required"]),
	}
}

// newGPURequirement returns the requirement of the gpu device name for a unit of resourceType, and false when the
// device is not a gpu device of one of gpuTypes.
func newGPURequirement(name string, resourceType dbCluster.ResourceType, device deviceConfig.Device, gpuTypes ...string) (DeviceRequirement, bool) {
	if device["type"] != "gpu" || !slices.Contains(gpuTypes, device["gputype"]) {
		return DeviceRequirement{}, false
	}

	gpu := newDeviceRequirement(name, resourceType, device)
	gpu.VendorID = device["vendorid"]
	gpu.ProductID = device["productid"]
	return gpu, true
}

// gpuPhysical is a whole physical GPU.
type gpuPhysical struct{}

// ResourceType returns gpu_physical.
func (gpuPhysical) ResourceType() dbCluster.ResourceType {
	return dbCluster.ResourceTypeGPUPhysical
}

// Family returns the GPU family.
func (gpuPhysical) Family() *UnitFamily {
	return FamilyGPU
}

// Requirement returns the requirement of a gpu device with the physical gputype, or without a gputype.
func (gpuPhysical) Requirement(name string, device deviceConfig.Device) (DeviceRequirement, bool, error) {
	gpu, ok := newGPURequirement(name, dbCluster.ResourceTypeGPUPhysical, device, "", "physical")
	return gpu, ok, nil
}

// Matches reports true: a physical GPU has no selector.
func (gpuPhysical) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
}

// Whole reports true.
func (gpuPhysical) Whole() bool {
	return true
}

// Parent returns "".
func (gpuPhysical) Parent(dbCluster.DeviceUnits) string {
	return ""
}

// gpuSRIOV is a virtual function of a GPU.
type gpuSRIOV struct{}

// ResourceType returns gpu_sriov.
func (gpuSRIOV) ResourceType() dbCluster.ResourceType {
	return dbCluster.ResourceTypeGPUSRIOV
}

// Family returns the GPU family.
func (gpuSRIOV) Family() *UnitFamily {
	return FamilyGPU
}

// Requirement returns the requirement of a gpu device with the sriov gputype.
func (gpuSRIOV) Requirement(name string, device deviceConfig.Device) (DeviceRequirement, bool, error) {
	gpu, ok := newGPURequirement(name, dbCluster.ResourceTypeGPUSRIOV, device, "sriov")
	return gpu, ok, nil
}

// Matches reports true: a GPU VF has no selector.
func (gpuSRIOV) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
}

// Whole reports true.
func (gpuSRIOV) Whole() bool {
	return true
}

// Parent returns "".
func (gpuSRIOV) Parent(dbCluster.DeviceUnits) string {
	return ""
}

// gpuMIG is a MIG GPU instance.
type gpuMIG struct{}

// ResourceType returns gpu_mig.
func (gpuMIG) ResourceType() dbCluster.ResourceType {
	return dbCluster.ResourceTypeGPUMIG
}

// Family returns the GPU family.
func (gpuMIG) Family() *UnitFamily {
	return FamilyGPU
}

// Requirement returns the requirement of a gpu device with the mig gputype, with its MIG selector.
func (gpuMIG) Requirement(name string, device deviceConfig.Device) (DeviceRequirement, bool, error) {
	gpu, ok := newGPURequirement(name, dbCluster.ResourceTypeGPUMIG, device, "mig")
	if !ok {
		return DeviceRequirement{}, false, nil
	}

	err := setMIGSelector(&gpu, device)
	if err != nil {
		return DeviceRequirement{}, false, err
	}

	return gpu, true, nil
}

// Matches reports whether the MIG device of row has the UUID, the GI, the CI and the parent GPU that want selects.
func (gpuMIG) Matches(want DeviceRequirement, row dbCluster.DeviceUnits) bool {
	if want.MIGUUID != "" && row.GroupKey != want.MIGUUID {
		return false
	}

	if want.MIGGI >= 0 && (row.MIGGI == nil || *row.MIGGI != want.MIGGI) {
		return false
	}

	if want.MIGCI >= 0 && (row.MIGCI == nil || *row.MIGCI != want.MIGCI) {
		return false
	}

	if want.ParentPCI != "" && row.PCIAddress != want.ParentPCI {
		return false
	}

	return true
}

// Whole reports false: a MIG device is a part of a GPU.
func (gpuMIG) Whole() bool {
	return false
}

// Parent returns the PCI address of the GPU of the MIG device.
func (gpuMIG) Parent(row dbCluster.DeviceUnits) string {
	return row.PCIAddress
}

// setMIGSelector sets the MIG selector of gpu from mig.uuid, mig.gi and mig.ci, or a CDI id of the device.
func setMIGSelector(gpu *DeviceRequirement, device deviceConfig.Device) error {
	// The inventory keys a MIG device by its UUID with the MIG- prefix, which mig.uuid can leave out.
	gpu.MIGUUID = device["mig.uuid"]
	if gpu.MIGUUID != "" && !strings.HasPrefix(gpu.MIGUUID, "MIG-") {
		gpu.MIGUUID = "MIG-" + gpu.MIGUUID
	}

	if device["mig.gi"] != "" {
		gi, err := strconv.ParseInt(device["mig.gi"], 10, 64)
		if err != nil {
			return fmt.Errorf("Invalid \"mig.gi\": %w", err)
		}

		gpu.MIGGI = gi
	}

	if device["mig.ci"] != "" {
		ci, err := strconv.ParseInt(device["mig.ci"], 10, 64)
		if err != nil {
			return fmt.Errorf("Invalid \"mig.ci\": %w", err)
		}

		gpu.MIGCI = ci
	}

	// mig.gi and mig.ci number the MIG devices of one GPU, so the pci of the parent GPU limits the match.
	if device["pci"] != "" {
		gpu.ParentPCI = pci.NormaliseAddress(device["pci"])
	}

	// A CDI id of the form "<vendor>/mig=MIG-<uuid>" names one MIG device by its UUID. An indexed CDI id names a
	// MIG device by its position on one host, which placement cannot resolve on a different member.
	_, name, ok := strings.Cut(device["id"], "/mig=")
	if ok && !strings.HasPrefix(name, "MIG-") {
		return fmt.Errorf("Indexed MIG CDI id %q cannot be placed, use mig.uuid, or mig.gi and mig.ci", device["id"])
	}

	if ok {
		gpu.MIGUUID = name
	}

	return nil
}

// nicAccel is a virtual function of an accelerated network card.
type nicAccel struct{}

// ResourceType returns nic_accel.
func (nicAccel) ResourceType() dbCluster.ResourceType {
	return dbCluster.ResourceTypeNICAccel
}

// Family returns the NIC family.
func (nicAccel) Family() *UnitFamily {
	return FamilyNIC
}

// Requirement returns the requirement of a nic device with acceleration set to sriov or vdpa.
func (nicAccel) Requirement(name string, device deviceConfig.Device) (DeviceRequirement, bool, error) {
	if device["type"] != "nic" || (device["acceleration"] != "sriov" && device["acceleration"] != "vdpa") {
		return DeviceRequirement{}, false, nil
	}

	return newDeviceRequirement(name, dbCluster.ResourceTypeNICAccel, device), true, nil
}

// Matches reports true: an accelerated NIC VF has no selector.
func (nicAccel) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
}

// Whole reports false.
func (nicAccel) Whole() bool {
	return false
}

// Parent returns "".
func (nicAccel) Parent(dbCluster.DeviceUnits) string {
	return ""
}

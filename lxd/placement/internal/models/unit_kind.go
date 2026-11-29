package models

import (
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// UnitFamily is the placement policy that the device kinds of one family share.
type UnitFamily struct {
	// ID is the family of the resource types in the database. The families select their units in ID order. The
	// first family with a unit gives the accelerator NUMA node of the claim, and the units of the later families
	// prefer its node.
	ID dbCluster.DeviceFamily
}

var (
	// FamilyGPU is the family of the GPU kinds.
	FamilyGPU = &UnitFamily{
		ID: dbCluster.DeviceFamilyGPU,
	}

	// FamilyNIC is the family of the accelerated NIC kind.
	FamilyNIC = &UnitFamily{
		ID: dbCluster.DeviceFamilyNIC,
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

	// Matches reports whether a unit of row serves want, after the checks of the resource type, the vendor and the
	// product.
	Matches(want DeviceRequirement, row dbCluster.DeviceUnits) bool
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

// Matches reports true: a physical GPU has no selector.
func (gpuPhysical) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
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

// Matches reports true: a GPU VF has no selector.
func (gpuSRIOV) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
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

// Matches reports whether the MIG device of row has the UUID, the GI and the CI that want selects.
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

	return true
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

// Matches reports true: an accelerated NIC VF has no selector.
func (nicAccel) Matches(DeviceRequirement, dbCluster.DeviceUnits) bool {
	return true
}

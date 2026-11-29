//go:build linux && cgo && !agent

package cluster

import (
	"context"
	"database/sql"
	"fmt"
)

// ResourceType is the fixed ID of a row in the resource_types table.
type ResourceType int64

const (
	// ResourceTypeGPUMIG is a MIG GPU instance.
	ResourceTypeGPUMIG ResourceType = 1

	// ResourceTypeGPUPhysical is a whole physical GPU.
	ResourceTypeGPUPhysical ResourceType = 2

	// ResourceTypeGPUSRIOV is a virtual function of a GPU.
	ResourceTypeGPUSRIOV ResourceType = 3

	// ResourceTypeNICAccel is a virtual function of an accelerated network card.
	ResourceTypeNICAccel ResourceType = 4

	// ResourceTypeCPUDedicated is a CPU that one instance can hold exclusively.
	ResourceTypeCPUDedicated ResourceType = 5

	// ResourceTypeCPUShared is a CPU that many instances share.
	ResourceTypeCPUShared ResourceType = 6

	// ResourceTypeCPUReserved is a CPU of the LXD daemon.
	ResourceTypeCPUReserved ResourceType = 7

	// ResourceTypeCPUExcluded is a CPU that LXD does not use.
	ResourceTypeCPUExcluded ResourceType = 8
)

// resourceTypeNames maps each resource type to its name in the resource_types table.
var resourceTypeNames = map[ResourceType]string{
	ResourceTypeGPUMIG:       "gpu_mig",
	ResourceTypeGPUPhysical:  "gpu_physical",
	ResourceTypeGPUSRIOV:     "gpu_sriov",
	ResourceTypeNICAccel:     "nic_accel",
	ResourceTypeCPUDedicated: "cpu_dedicated",
	ResourceTypeCPUShared:    "cpu_shared",
	ResourceTypeCPUReserved:  "cpu_reserved",
	ResourceTypeCPUExcluded:  "cpu_excluded",
}

// DeviceFamily is a family of device resource types that share one placement policy. A family with a lower value
// selects its units first, and gives the accelerator NUMA node of a claim first.
type DeviceFamily int64

const (
	// DeviceFamilyGPU is the family of the GPU resource types.
	DeviceFamilyGPU DeviceFamily = 1

	// DeviceFamilyNIC is the family of the accelerated NIC resource type.
	DeviceFamilyNIC DeviceFamily = 2
)

// deviceFamilies maps each device resource type to its family.
var deviceFamilies = map[ResourceType]DeviceFamily{
	ResourceTypeGPUMIG:      DeviceFamilyGPU,
	ResourceTypeGPUPhysical: DeviceFamilyGPU,
	ResourceTypeGPUSRIOV:    DeviceFamilyGPU,
	ResourceTypeNICAccel:    DeviceFamilyNIC,
}

// FamilyOf returns the family of resourceType, and false when resourceType is not a device resource type.
func FamilyOf(resourceType ResourceType) (DeviceFamily, bool) {
	family, ok := deviceFamilies[resourceType]
	return family, ok
}

// createResourceTypes inserts the fixed rows of the resource_types table.
// This is used to initialize the LXD database.
func createResourceTypes(ctx context.Context, tx *sql.Tx) error {
	for id, name := range resourceTypeNames {
		_, err := tx.ExecContext(ctx, `INSERT INTO resource_types (id, name) VALUES (?, ?)`, id, name)
		if err != nil {
			return fmt.Errorf("Failed inserting resource type %q: %w", name, err)
		}
	}

	return nil
}

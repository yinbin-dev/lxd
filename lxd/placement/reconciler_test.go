package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

func TestReconcilerMatchDevices(t *testing.T) {
	gpu := func(name string, required bool, vendor string) models.DeviceRequirement {
		return models.DeviceRequirement{
			Device:       name,
			ResourceType: dbCluster.ResourceTypeGPUPhysical,
			VendorID:     vendor,
			MIGGI:        -1,
			MIGCI:        -1,
			Required:     required,
		}
	}

	held := func(inventoryID int64) dbCluster.DeviceClaim {
		return dbCluster.DeviceClaim{
			ResourceType: dbCluster.ResourceTypeGPUPhysical,
			InventoryID:  inventoryID,
		}
	}

	unitRow := func(id int64, vendor string) dbCluster.DeviceUnits {
		return dbCluster.DeviceUnits{
			InventoryRow: dbCluster.InventoryRow{
				ID:           id,
				ResourceType: dbCluster.ResourceTypeGPUPhysical,
			},
			Vendor: vendor,
		}
	}

	newReconciler := func() *reconciler {
		return &reconciler{
			target: ReconcileTarget{
				LocalConfig: map[string]string{
					"volatile.gpu0.unmet": "true",
					"volatile.gpu3.unmet": "true",
					"volatile.gpu9.unmet": "true",
				},
			},
			have: dbCluster.InstanceClaim{
				Devices: map[string]dbCluster.DeviceClaim{
					"gpu0": held(1),
					"gpu1": held(2),
					"gpu2": held(3),
				},
			},
			want: CapabilityRequirement{
				Devices: []models.DeviceRequirement{
					gpu("gpu0", true, "10de"),
					gpu("gpu1", true, "10de"),
					gpu("gpu3", false, ""),
					gpu("gpu4", true, ""),
				},
			},
			units: map[int64]dbCluster.DeviceUnits{
				1: unitRow(1, "10de"),
				2: unitRow(2, "1002"),
				3: unitRow(3, "10de"),
			},
			unmet: map[string]string{},
		}
	}

	// gpu0 keeps its unit, gpu1 gets a unit that fits, gpu2 is not in the config, the preferred gpu3 waits for the
	// next move, and gpu4 gets a unit.
	r := newReconciler()
	r.matchDevices()
	assert.Equal(t, []string{"gpu1", "gpu4"}, deviceNames(r.deficit.Devices))
	assert.ElementsMatch(t, []string{"gpu1", "gpu2"}, r.release)
	assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "", "volatile.gpu9.unmet": ""}, r.unmet)
	assert.False(t, r.agrees())

	// A claim that keeps its held units releases nothing, and gets only the units of the devices without one.
	r = newReconciler()
	r.policy.keepsHeld = true
	r.matchDevices()
	assert.Equal(t, []string{"gpu4"}, deviceNames(r.deficit.Devices))
	assert.Empty(t, r.release)

	// A claim that keeps its CPUs and needs no device agrees.
	r = &reconciler{keepCPUs: true}
	assert.True(t, r.agrees())
}

func TestReconcilerStoppedUpdateWithoutCPUs(t *testing.T) {
	// A stopped instance that holds only a GPU, and asks for CPUs, keeps its claim as it is.
	r := &reconciler{
		policy: IntentStoppedUpdate.policy(),
		have: dbCluster.InstanceClaim{
			Devices: map[string]dbCluster.DeviceClaim{"gpu0": {ResourceType: dbCluster.ResourceTypeGPUPhysical, InventoryID: 1}},
		},
		want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 4},
	}

	assert.NoError(t, r.matchCPUs())
	assert.False(t, r.planCPUs)
	assert.True(t, r.agrees())
}

// deviceNames returns the names of devices.
func deviceNames(devices []models.DeviceRequirement) []string {
	names := make([]string, 0, len(devices))
	for _, device := range devices {
		names = append(names, device.Device)
	}

	return names
}

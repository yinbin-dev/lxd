package models

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

func TestDeviceRequirementMatchesParentPCI(t *testing.T) {
	gi := int64(1)
	ci := int64(0)
	row := func(pciAddress string) dbCluster.DeviceUnits {
		return dbCluster.DeviceUnits{InventoryRow: dbCluster.InventoryRow{
			ResourceType: dbCluster.ResourceTypeGPUMIG,
			PCIAddress:   pciAddress,
			MIGGI:        &gi,
			MIGCI:        &ci,
		}}
	}

	requirement := DeviceRequirement{
		ResourceType: dbCluster.ResourceTypeGPUMIG,
		MIGGI:        1,
		MIGCI:        0,
		ParentPCI:    "0000:41:00.0",
	}

	assert.True(t, requirement.Matches(row("0000:41:00.0")))
	assert.False(t, requirement.Matches(row("0000:81:00.0")))

	requirement.ParentPCI = ""
	assert.True(t, requirement.Matches(row("0000:81:00.0")))
}

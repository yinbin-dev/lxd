package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

func TestKindOf(t *testing.T) {
	for _, kind := range UnitKinds() {
		got, ok := KindOf(kind.ResourceType())
		require.True(t, ok, dbCluster.ResourceTypeName(kind.ResourceType()))
		assert.Equal(t, kind, got)

		// The family of the kind is the family of its resource type in the database.
		family, ok := dbCluster.FamilyOf(kind.ResourceType())
		require.True(t, ok)
		assert.Equal(t, family, kind.Family().ID)
	}

	for _, resourceType := range []dbCluster.ResourceType{0, dbCluster.ResourceTypeCPUDedicated, dbCluster.ResourceTypeCPUShared} {
		_, ok := KindOf(resourceType)
		assert.False(t, ok, dbCluster.ResourceTypeName(resourceType))

		device := DeviceRequirement{ResourceType: resourceType}
		assert.Nil(t, device.Family())
		assert.False(t, device.Matches(dbCluster.DeviceUnits{InventoryRow: dbCluster.InventoryRow{ResourceType: resourceType}}))
	}
}

func TestUnitFamilies(t *testing.T) {
	families := UnitFamilies()
	require.NotEmpty(t, families)
	for i, family := range families {
		if i > 0 {
			assert.Less(t, families[i-1].ID, family.ID)
		}
	}
}

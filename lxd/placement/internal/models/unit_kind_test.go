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
		require.NotNil(t, family.Reserve)
		if i > 0 {
			assert.Less(t, families[i-1].ID, family.ID)
		}
	}
}

func TestLadderShapeSteps(t *testing.T) {
	tests := []struct {
		name  string
		shape LadderShape
		count int
		want  []int
	}{
		{name: "All or none without devices", shape: LadderAllOrNone, count: 0, want: []int{0}},
		{name: "All or none", shape: LadderAllOrNone, count: 2, want: []int{2, 0}},
		{name: "Count down without devices", shape: LadderCountDown, count: 0, want: []int{0}},
		{name: "Count down", shape: LadderCountDown, count: 2, want: []int{2, 1, 0}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.shape.Steps(tt.count))
		})
	}
}

func TestClaimRungPreferred(t *testing.T) {
	assert.Equal(t, 3, ClaimRung{GPUs: true}.Preferred(FamilyGPU, 3))
	assert.Equal(t, 0, ClaimRung{GPUs: false}.Preferred(FamilyGPU, 3))
	assert.Equal(t, 1, ClaimRung{NICs: 1}.Preferred(FamilyNIC, 3))
	assert.Equal(t, 0, ClaimRung{GPUs: true, NICs: 1}.Preferred(nil, 3))
}

func TestUnitKindWholeAndParent(t *testing.T) {
	row := dbCluster.DeviceUnits{InventoryRow: dbCluster.InventoryRow{PCIAddress: "0000:41:00.0"}}
	for _, tt := range []struct {
		kind   UnitKind
		whole  bool
		parent string
	}{
		{kind: gpuPhysical{}, whole: true},
		{kind: gpuSRIOV{}, whole: true},
		{kind: gpuMIG{}, parent: "0000:41:00.0"},
		{kind: nicAccel{}},
	} {
		name := dbCluster.ResourceTypeName(tt.kind.ResourceType())
		assert.Equal(t, tt.whole, tt.kind.Whole(), name)
		assert.Equal(t, tt.parent, tt.kind.Parent(row), name)
	}
}

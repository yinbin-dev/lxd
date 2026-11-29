package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

func TestCPUClaimAgreesCPUSet(t *testing.T) {
	cpuRows := map[int64]dbCluster.CPURow{
		0: {CPU: 0, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUDedicated},
		2: {CPU: 2, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUShared},
		3: {CPU: 3, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUShared},
		8: {CPU: 8, NUMANode: 1, Pool: dbCluster.ResourceTypeCPUShared},
		9: {CPU: 9, NUMANode: 1, Pool: dbCluster.ResourceTypeCPUShared},
		7: {CPU: 7, NUMANode: 0, Pool: dbCluster.ResourceTypeCPUExcluded},
	}

	have := dbCluster.InstanceClaim{
		DedicatedCPUs: []int64{0},
		SharedCPUs:    []dbCluster.NodeCount{{NUMANode: 0, Count: 2}},
	}

	tests := []struct {
		name   string
		cpuSet []int64
		want   bool
	}{
		{name: "The same CPUs agree", cpuSet: []int64{0, 2, 3}, want: true},
		{name: "Shared CPUs on a different node do not agree", cpuSet: []int64{0, 8, 9}, want: false},
		{name: "A CPU outside the two pools does not agree", cpuSet: []int64{0, 2, 7}, want: false},
		{name: "A CPU that the member does not have does not agree", cpuSet: []int64{0, 2, 42}, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agrees, err := cpuClaimAgrees(have, CapabilityRequirement{CPUSet: test.cpuSet}, false, cpuRows)
			require.NoError(t, err)
			assert.Equal(t, test.want, agrees)
		})
	}
}

func TestCPUClaimAgreesNUMANodes(t *testing.T) {
	have := dbCluster.InstanceClaim{
		DedicatedCPUs:   []int64{0, 1},
		DedicatedOnNode: map[int64]int64{0: 2},
	}

	want := CapabilityRequirement{
		CPUPool:  CPUPoolDedicated,
		CPUCount: 2,
	}

	tests := []struct {
		name  string
		nodes []int64
		want  bool
	}{
		{name: "No limits.cpu.nodes agrees", want: true},
		{name: "The node of the dedicated CPUs agrees", nodes: []int64{0}, want: true},
		{name: "A different node does not agree", nodes: []int64{1}, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			want.RequestedNUMANodes = test.nodes
			agrees, err := cpuClaimAgrees(have, want, false, nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, agrees)
		})
	}
}

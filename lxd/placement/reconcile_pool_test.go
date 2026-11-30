package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

func TestCPUClaimAgreesPool(t *testing.T) {
	dedicated := dbCluster.InstanceClaim{
		DedicatedCPUs:   []int64{0, 1},
		DedicatedOnNode: map[int64]int64{0: 2},
	}

	shared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 1, Count: 2}}}

	// Only a cpuset can give a claim with CPUs of the two pools.
	both := dbCluster.InstanceClaim{
		DedicatedCPUs:   []int64{0},
		DedicatedOnNode: map[int64]int64{0: 1},
		SharedCPUs:      []dbCluster.NodeCount{{NUMANode: 1, Count: 1}},
	}

	tests := []struct {
		name      string
		have      dbCluster.InstanceClaim
		pool      string
		count     int64
		nodes     []int64
		runningVM bool
		want      bool
		wantErr   error
	}{
		{name: "No CPU request agrees with no CPUs", pool: "", want: true},
		{name: "No CPU request does not agree with CPUs", have: shared, pool: ""},
		{name: "Dedicated at the same count", have: dedicated, pool: CPUPoolDedicated, count: 2, want: true},
		{name: "Dedicated at a different count", have: dedicated, pool: CPUPoolDedicated, count: 3},
		{name: "Shared at the same count", have: shared, pool: CPUPoolShared, count: 2, want: true},
		{name: "Shared claim for a dedicated request", have: shared, pool: CPUPoolDedicated, count: 2},
		{name: "prefer_dedicated keeps dedicated", have: dedicated, pool: models.CPUPoolPreferDedicated, count: 2, want: true},
		{name: "prefer_dedicated keeps shared", have: shared, pool: models.CPUPoolPreferDedicated, count: 2, want: true},
		{name: "prefer_dedicated without CPUs", pool: models.CPUPoolPreferDedicated, count: 2},
		{name: "Both pools for dedicated at the dedicated count", have: both, pool: CPUPoolDedicated, count: 1},
		{name: "Both pools for dedicated at the total count", have: both, pool: CPUPoolDedicated, count: 2},
		{name: "Both pools for shared at the total count", have: both, pool: CPUPoolShared, count: 2},
		{name: "Both pools for prefer_dedicated", have: both, pool: models.CPUPoolPreferDedicated, count: 2},
		{name: "Both pools of a running VM for dedicated", have: both, pool: CPUPoolDedicated, count: 2, runningVM: true},
		{name: "Both pools of a running VM for shared", have: both, pool: CPUPoolShared, count: 2, runningVM: true},
		{name: "Running VM from shared to dedicated", have: shared, pool: CPUPoolDedicated, count: 2, runningVM: true, wantErr: ErrRunningVMPoolChange},
		{name: "Running VM from dedicated to shared", have: dedicated, pool: CPUPoolShared, count: 2, runningVM: true, wantErr: ErrRunningVMPoolChange},
		{name: "Running VM without CPUs", pool: CPUPoolDedicated, count: 2, runningVM: true},
		{name: "Running VM with prefer_dedicated", have: shared, pool: models.CPUPoolPreferDedicated, count: 4, runningVM: true},
		{name: "Dedicated on the permitted nodes", have: dedicated, pool: CPUPoolDedicated, count: 2, nodes: []int64{0}, want: true},
		{name: "Dedicated on a different node", have: dedicated, pool: CPUPoolDedicated, count: 2, nodes: []int64{1}},
		{name: "Shared on a different node", have: shared, pool: CPUPoolShared, count: 2, nodes: []int64{0}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			want := CapabilityRequirement{
				CPUPool:            test.pool,
				CPUCount:           test.count,
				RequestedNUMANodes: test.nodes,
			}

			agrees, err := cpuClaimAgrees(test.have, want, test.runningVM, nil)
			assert.ErrorIs(t, err, test.wantErr)
			assert.Equal(t, test.want, agrees)
		})
	}
}

func TestMovesCPUPool(t *testing.T) {
	dedicated := dbCluster.InstanceClaim{DedicatedCPUs: []int64{0}}
	shared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 1}}}

	tests := []struct {
		name string
		have dbCluster.InstanceClaim
		pool string
		want bool
	}{
		{name: "Dedicated to shared", have: dedicated, pool: CPUPoolShared, want: true},
		{name: "Shared to dedicated", have: shared, pool: CPUPoolDedicated, want: true},
		{name: "Dedicated stays", have: dedicated, pool: CPUPoolDedicated},
		{name: "A plan without CPUs", have: shared, pool: ""},
		{name: "A claim without CPUs", pool: CPUPoolDedicated},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := &ClaimPlan{}
			plan.Rung.Pool = test.pool
			assert.Equal(t, test.want, movesCPUPool(test.have, plan))
		})
	}
}

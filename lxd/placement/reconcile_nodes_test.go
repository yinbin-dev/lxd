package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/models"
)

func TestCheckScaleUpNodes(t *testing.T) {
	// Node 0 has dedicated CPUs 0-7, and node 1 has dedicated CPUs 8-15. Each node has a shared limit of 16.
	capacity := dbCluster.MemberCapacity{
		CPUPools: map[int64]dbCluster.ResourceType{},
		CPUNode:  map[int64]int64{},
		Shared:   []dbCluster.SharedNode{{NUMANode: 0, Limit: 16}, {NUMANode: 1, Limit: 16}},
	}

	for cpu := range int64(16) {
		capacity.CPUPools[cpu] = dbCluster.ResourceTypeCPUDedicated
		capacity.CPUNode[cpu] = cpu / 8
	}

	smallShared := capacity
	smallShared.Shared = []dbCluster.SharedNode{{NUMANode: 0, Limit: 6}, {NUMANode: 1, Limit: 6}}

	both := []int64{0, 1}
	dedicated := func(cpus ...int64) *ClaimPlan {
		return &ClaimPlan{Rung: models.ClaimRung{Pool: CPUPoolDedicated}, DedicatedCPUs: cpus, AllowedNodes: both}
	}

	shared := func(quantities map[int64]int64) *ClaimPlan {
		plan := &ClaimPlan{Rung: models.ClaimRung{Pool: CPUPoolShared}, AllowedNodes: both}
		for node, quantity := range quantities {
			plan.Units = append(plan.Units, models.PlannedUnit{ResourceType: dbCluster.ResourceTypeCPUShared, NUMANode: node, Quantity: quantity})
		}

		return plan
	}

	heldDedicated := dbCluster.InstanceClaim{DedicatedCPUs: []int64{0, 1, 2, 3}, DedicatedOnNode: map[int64]int64{0: 4}}
	heldShared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 4}}}
	onlyNode1 := dedicated(8, 9, 10, 11, 12, 13)
	onlyNode1.AllowedNodes = []int64{1}

	tests := []struct {
		name     string
		have     dbCluster.InstanceClaim
		want     CapabilityRequirement
		plan     *ClaimPlan
		capacity dbCluster.MemberCapacity
		reject   bool
	}{
		{name: "An increase on a new node", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, plan: dedicated(0, 1, 2, 3, 8, 9), capacity: capacity, reject: true},
		{name: "An increase on the held node", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, plan: dedicated(0, 1, 2, 3, 4, 5), capacity: capacity},
		{name: "An increase that no node can hold", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 10}, plan: dedicated(0, 1, 2, 3, 4, 5, 6, 7, 8, 9), capacity: capacity},
		{name: "A decrease on a new node", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 2}, plan: dedicated(8, 9), capacity: capacity},
		{name: "The allowed nodes exclude the held node", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6, RequestedNUMANodes: []int64{1}}, plan: onlyNode1, capacity: capacity},
		{name: "An explicit pool change", have: heldShared, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, plan: dedicated(8, 9, 10, 11, 12, 13), capacity: capacity},
		{name: "A prefer_dedicated claim that moves to shared on a new node", have: heldDedicated, want: CapabilityRequirement{CPUPool: models.CPUPoolPreferDedicated, CPUCount: 6}, plan: shared(map[int64]int64{1: 6}), capacity: capacity, reject: true},
		{name: "A shared increase on a new node", have: heldShared, want: CapabilityRequirement{CPUPool: CPUPoolShared, CPUCount: 8}, plan: shared(map[int64]int64{0: 4, 1: 4}), capacity: capacity, reject: true},
		{name: "A shared increase past the limit of each node", have: heldShared, want: CapabilityRequirement{CPUPool: CPUPoolShared, CPUCount: 8}, plan: shared(map[int64]int64{0: 4, 1: 4}), capacity: smallShared},
		{name: "No held CPUs", want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, plan: dedicated(8, 9, 10, 11, 12, 13), capacity: capacity},
		{name: "No plan", have: heldDedicated, want: CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, capacity: capacity},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkScaleUpNodes(tt.have, tt.want, tt.plan, tt.capacity)
			if tt.reject {
				assert.ErrorIs(t, err, ErrCPUsOnNewNUMANode)
				return
			}

			assert.NoError(t, err)
		})
	}

	err := checkScaleUpNodes(heldDedicated, CapabilityRequirement{CPUPool: CPUPoolDedicated, CPUCount: 6}, dedicated(0, 1, 2, 3, 8, 9), capacity)
	assert.EqualError(t, err, "Cannot add CPUs to the instance on a NUMA node that it does not use: the new CPUs need NUMA nodes [1], and the instance uses NUMA nodes [0]")
}

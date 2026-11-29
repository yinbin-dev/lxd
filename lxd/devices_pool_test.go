package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/shared/api"
)

func TestIntersectCPUs(t *testing.T) {
	assert.Equal(t, []int64{3, 1}, intersectCPUs([]int64{3, 2, 1}, []int64{1, 3, 5}))
	assert.Equal(t, []int64{}, intersectCPUs([]int64{2}, nil))
}

func TestNumaPool(t *testing.T) {
	// The CPUs 4 and 5 of the NUMA node are in isolcpus, so the balancer does not give them out.
	assert.Equal(t, []int64{4, 5}, numaPool([]int64{4, 5}, []int64{0, 1}, false))
	assert.Equal(t, []int64{}, numaPool([]int64{4, 5}, []int64{0, 1}, true))
	assert.Equal(t, []int64{5}, numaPool([]int64{4, 5}, []int64{0, 5}, true))
	assert.Equal(t, []int64{0, 1}, numaPool(nil, []int64{0, 1}, true))
}

func TestWideCPUMask(t *testing.T) {
	assert.Equal(t, []string{"2,3,9", "2,3,9"}, wideCPUMask([]int64{2, 3, 9}, 2))
	assert.Equal(t, []string{}, wideCPUMask([]int64{2}, 0))
}

// balanceInstance is an instance with only the fields that the balancer reads.
type balanceInstance struct {
	instance.Instance

	instanceType instancetype.Type
	config       map[string]string
}

// ID returns the ID of the instance.
func (i *balanceInstance) ID() int {
	return 1
}

// Name returns the name of the instance.
func (i *balanceInstance) Name() string {
	return "c1"
}

// Project returns the project of the instance.
func (i *balanceInstance) Project() api.Project {
	return api.Project{Name: api.ProjectDefaultName}
}

// Type returns the type of the instance.
func (i *balanceInstance) Type() instancetype.Type {
	return i.instanceType
}

// ExpandedConfig returns the config of the instance.
func (i *balanceInstance) ExpandedConfig() map[string]string {
	return i.config
}

func TestBalanceClaim(t *testing.T) {
	cpus := []int64{0, 1, 2, 3, 4, 5, 6, 7}
	topologyCPUs := []int64{0, 4, 1, 5, 2, 6, 3, 7}
	numaNodeToCPU := map[int64][]int64{0: {0, 1, 2, 3}, 1: {4, 5, 6, 7}}
	shared := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 1, Count: 2}, {NUMANode: 0, Count: 3}}}
	dedicated := dbCluster.InstanceClaim{DedicatedCPUs: []int64{6, 2, 3}}
	pinned := map[string]string{"limits.cpu.pin_strategy": "auto"}

	tests := []struct {
		name         string
		instanceType instancetype.Type
		config       map[string]string
		claim        dbCluster.InstanceClaim
		balanceCPUs  []int64
		wantFixed    []int64
		wantSet      []string
	}{
		{
			name:         "Pinned VM with a shared claim gets its pins in the order of the claim",
			instanceType: instancetype.VM,
			config:       pinned,
			claim:        shared,
			balanceCPUs:  cpus,
			wantFixed:    []int64{0, 1, 2, 4, 5},
			wantSet:      []string{"4", "5", "0", "1", "2"},
		},
		{
			name:         "Pinned VM repeats the shared CPUs of a node for its vCPUs",
			instanceType: instancetype.VM,
			config:       pinned,
			claim:        shared,
			balanceCPUs:  []int64{0, 4},
			wantFixed:    []int64{0, 4},
			wantSet:      []string{"4", "4", "0", "0", "0"},
		},
		{
			name:         "VM with a dedicated claim gets its pins in the order of the CPU topology",
			instanceType: instancetype.VM,
			claim:        dedicated,
			balanceCPUs:  cpus,
			wantFixed:    []int64{2, 3, 6},
			wantSet:      []string{"2", "6", "3"},
		},
		{
			name:         "VM without a pin gets a wide mask on the shared CPUs of each node",
			instanceType: instancetype.VM,
			claim:        shared,
			balanceCPUs:  []int64{1, 2, 6},
			wantSet:      []string{"6", "6", "1,2", "1,2", "1,2"},
		},
		{
			name:         "Container with a shared claim gets no ordered set",
			instanceType: instancetype.Container,
			claim:        shared,
			balanceCPUs:  cpus,
			wantFixed:    []int64{0, 1, 2, 4, 5},
		},
		{
			name:         "Container with a dedicated claim gets no ordered set",
			instanceType: instancetype.Container,
			claim:        dedicated,
			balanceCPUs:  cpus,
			wantFixed:    []int64{2, 3, 6},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inst := &balanceInstance{
				instanceType: tt.instanceType,
				config:       tt.config,
			}

			fixedInstances := map[int64][]instance.Instance{}
			maskedInstances := map[instance.Instance][]string{}
			load := newSharedLoad(tt.balanceCPUs, numaNodeToCPU, nil)
			balanceClaim(inst, tt.claim, cpus, tt.balanceCPUs, topologyCPUs, load, fixedInstances, maskedInstances)

			fixed := make([]int64, 0, len(fixedInstances))
			for cpu := range fixedInstances {
				fixed = append(fixed, cpu)
			}

			assert.ElementsMatch(t, tt.wantFixed, fixed)

			set, ok := maskedInstances[inst]
			assert.Equal(t, tt.wantSet != nil, ok)
			assert.Equal(t, tt.wantSet, set)
		})
	}
}

func TestMemoryNodes(t *testing.T) {
	cpuNode := map[int64]int64{0: 0, 1: 0, 4: 1, 5: 1}
	claims := map[int64]dbCluster.InstanceClaim{1: {SharedCPUs: []dbCluster.NodeCount{{NUMANode: 1, Count: 2}}}}
	set := []string{"5", "0,4"}

	tests := []struct {
		name         string
		instanceType instancetype.Type
		config       map[string]string
		claims       map[int64]dbCluster.InstanceClaim
		cpuNode      map[int64]int64
		want         string
	}{
		{name: "Container with a CPU claim", instanceType: instancetype.Container, claims: claims, cpuNode: cpuNode, want: "0,1"},
		{name: "Container with NUMA nodes", instanceType: instancetype.Container, config: map[string]string{"limits.cpu.nodes": "1"}, cpuNode: cpuNode, want: "0,1"},
		{name: "Container with a cpuset", instanceType: instancetype.Container, config: map[string]string{"limits.cpu": "0,4"}, cpuNode: cpuNode, want: "0,1"},
		{name: "Container with a CPU count", instanceType: instancetype.Container, config: map[string]string{"limits.cpu": "2"}, cpuNode: cpuNode, want: ""},
		{name: "Container without capability placement", instanceType: instancetype.Container, claims: claims, want: ""},
		{name: "VM with a CPU claim", instanceType: instancetype.VM, claims: claims, cpuNode: cpuNode, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inst := &balanceInstance{
				instanceType: tt.instanceType,
				config:       tt.config,
			}

			nodes, err := memoryNodes(inst, set, tt.claims, tt.cpuNode)
			assert.NoError(t, err)
			assert.Equal(t, tt.want, nodes)
		})
	}
}

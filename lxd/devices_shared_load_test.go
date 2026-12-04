package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// sharedRows returns the rows of shared CPUs 0-7 on NUMA node 0: SMT-2 cores of CPUs c and c+1, each core its own L2
// domain, and L3 domains of CPUs 0-3 and 4-7.
func sharedRows() []dbCluster.CPURow {
	rows := make([]dbCluster.CPURow, 0, 8)
	for cpu := range int64(8) {
		rows = append(rows, dbCluster.CPURow{
			CPU:         cpu,
			Core:        cpu - cpu%2,
			L2Domain:    cpu - cpu%2,
			CacheDomain: cpu - cpu%4,
			Pool:        dbCluster.ResourceTypeCPUShared,
		})
	}

	return rows
}

func TestSharedLoadLimit(t *testing.T) {
	cpus := []int64{0, 1, 2, 3, 4, 5, 6, 7}
	load := newSharedLoad(cpus, map[int64][]int64{0: cpus}, sharedRows())

	// No claim: a mean of 0 and a cap of 1 assignment.
	assert.Equal(t, int64(0), load.mean(0))
	assert.Equal(t, int64(1000), load.limit(0))

	// 12 claimed CPUs on 8 CPUs: a mean of 1.5 and a cap of 3 assignments.
	load.addClaim(dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 12}}})
	assert.Equal(t, int64(1500), load.mean(0))
	assert.Equal(t, int64(3000), load.limit(0))

	// 16 claimed CPUs: a mean of 2 and a cap of 3 assignments.
	load.addClaim(dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 4}}})
	assert.Equal(t, int64(3000), load.limit(0))
}

func TestSharedLoadPick(t *testing.T) {
	cpus := []int64{0, 1, 2, 3, 4, 5, 6, 7}
	load := newSharedLoad(cpus, map[int64][]int64{0: cpus}, sharedRows())
	load.addClaim(dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 8}}})

	// A mean of 1 and a cap of 2 assignments. A pick of 2 takes one whole core of the first L3 domain.
	picks := load.pick(0, 2)
	assert.Equal(t, []int64{0, 1}, picks)
	assert.Equal(t, []int64{0, 1}, load.pins(picks, 2))

	// The L3 domain of CPUs 4-7 has the lower load, thus the next pick of 4 takes it.
	assert.Equal(t, []int64{4, 5, 6, 7}, load.pick(0, 4))

	// CPUs 0 and 1 at the cap have no room.
	load.addPin(0)
	load.addPin(1)
	assert.Equal(t, []int64{2, 3, 4, 5, 6, 7}, load.pick(0, 8))
}

func TestSharedLoadPins(t *testing.T) {
	cpus := []int64{0, 1}
	load := newSharedLoad(cpus, map[int64][]int64{0: cpus}, sharedRows())

	// A VM with 5 vCPUs on 2 CPUs repeats the CPUs, the lowest load first.
	load.addPin(1)
	assert.Equal(t, []int64{0, 1, 0, 0, 1}, load.pins([]int64{0, 1}, 5))
	assert.Equal(t, int64(3000), load.slots[0].Load)
	assert.Equal(t, int64(3000), load.slots[1].Load)
}

func TestSharedLoadMask(t *testing.T) {
	cpus := []int64{0, 1, 2, 3}
	load := newSharedLoad(cpus, map[int64][]int64{0: cpus}, sharedRows())

	// 2 vCPUs on a mask of 4 CPUs add half an assignment to each CPU.
	load.addMask(cpus, 2)
	for _, cpu := range cpus {
		assert.Equal(t, int64(500), load.slots[cpu].Load)
	}

	// A CPU outside the shared pool has no load.
	load.addPin(9)
	_, ok := load.slots[9]
	assert.False(t, ok)
}

func TestClaimedSharedCPUs(t *testing.T) {
	claim := dbCluster.InstanceClaim{SharedCPUs: []dbCluster.NodeCount{{NUMANode: 0, Count: 2}, {NUMANode: 1, Count: 4}}}
	assert.Equal(t, int64(6), claimedSharedCPUs(claim))
	assert.Equal(t, int64(0), claimedSharedCPUs(dbCluster.InstanceClaim{DedicatedCPUs: []int64{1}}))
}

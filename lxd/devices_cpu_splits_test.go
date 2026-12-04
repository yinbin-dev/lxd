package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement"
)

func TestSplitLevels(t *testing.T) {
	pool := poolSlots(sharedRows(), dbCluster.ResourceTypeCPUShared)[0]

	assert.Empty(t, splitLevels([]int64{0, 1}, pool))
	assert.Equal(t, map[string]bool{splitLevelL1: true}, splitLevels([]int64{0, 1, 2}, pool))
	assert.Equal(t, map[string]bool{splitLevelL3: true}, splitLevels([]int64{2, 3, 4, 5}, pool))
	assert.Equal(t, map[string]bool{splitLevelL1: true, splitLevelL3: true}, splitLevels([]int64{3, 4}, pool))

	// An L2 module of 4 cores without SMT.
	module := []placement.CPUSlot{
		{CPU: 0, Core: 0},
		{CPU: 1, Core: 1},
		{CPU: 2, Core: 2},
		{CPU: 3, Core: 3},
	}

	assert.Equal(t, map[string]bool{splitLevelL2: true}, splitLevels([]int64{0, 1}, module))
	assert.Empty(t, splitLevels([]int64{0, 1, 2, 3}, module))
}

func TestCPUSplitsAdd(t *testing.T) {
	rows := sharedRows()
	pool := poolSlots(rows, dbCluster.ResourceTypeCPUShared)
	splits := newCPUSplits(rows)
	assert.False(t, splits.l2Shared)

	// 3 CPUs always take a part of a core: size. 2 CPUs on two L3 domains fit in one: balance.
	splits.add(placement.CPUPoolShared, map[int64][]int64{0: {0, 1, 2}}, pool, splitReasonBalance)
	splits.add(placement.CPUPoolShared, map[int64][]int64{0: {3, 4}}, pool, splitReasonBalance)

	// 6 CPUs are more than one L3 domain: size.
	splits.add(placement.CPUPoolDedicated, map[int64][]int64{0: {0, 1, 2, 3, 4, 5}}, pool, splitReasonFragmentation)

	assert.Equal(t, map[[3]string]int{
		{placement.CPUPoolShared, splitLevelL1, splitReasonSize}:    1,
		{placement.CPUPoolShared, splitLevelL1, splitReasonBalance}: 1,
		{placement.CPUPoolShared, splitLevelL3, splitReasonBalance}: 1,
		{placement.CPUPoolDedicated, splitLevelL3, splitReasonSize}: 1,
	}, splits.counts)
}

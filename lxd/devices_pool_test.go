package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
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

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIntersectCPUs(t *testing.T) {
	assert.Equal(t, []int64{3, 1}, intersectCPUs([]int64{3, 2, 1}, []int64{1, 3, 5}))
	assert.Equal(t, []int64{}, intersectCPUs([]int64{2}, nil))
}

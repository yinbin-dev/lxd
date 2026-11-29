package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// slot returns a CPU with its core, L2 domain, and L3 domain.
func slot(cpu int64, core int64, l2 int64, l3 int64) CPUSlot {
	return CPUSlot{
		CPU:      cpu,
		Core:     core,
		L2Domain: l2,
		L3Domain: l3,
	}
}

// smtCores returns the CPUs of SMT-2 cores in L3 domain l3, one L2 domain for each core. Core c has CPUs c and c+1.
// half lists the cores of which only CPU c is available.
func smtCores(l3 int64, cores []int64, half ...int64) []CPUSlot {
	var slots []CPUSlot
	for _, core := range cores {
		slots = append(slots, slot(core, core, core, l3))
		isHalf := false
		for _, h := range half {
			isHalf = isHalf || h == core
		}

		if !isHalf {
			slots = append(slots, slot(core+1, core, core, l3))
		}
	}

	return slots
}

func TestPickCPUs(t *testing.T) {
	tests := []struct {
		name      string
		slots     []CPUSlot
		count     int
		leastLoad bool
		want      []int64
	}{
		{
			name:  "the L3 level decides before the core level",
			slots: append(append(smtCores(0, []int64{0, 2, 4, 6}, 0, 2, 4, 6), smtCores(100, []int64{100})...), smtCores(200, []int64{200})...),
			count: 4,
			want:  []int64{0, 2, 4, 6},
		},
		{
			name:  "whole cores first",
			slots: smtCores(0, []int64{0, 2, 4}, 4),
			count: 2,
			want:  []int64{0, 1},
		},
		{
			name:  "a remainder takes a half-taken core before a whole core",
			slots: smtCores(0, []int64{0, 2, 4}, 4),
			count: 3,
			want:  []int64{0, 1, 4},
		},
		{
			name:  "best fit of the L3 domain",
			slots: append(smtCores(0, []int64{0, 2, 4, 6}), smtCores(100, []int64{100, 102})...),
			count: 4,
			want:  []int64{100, 101, 102, 103},
		},
		{
			name: "an L2 module that holds the request",
			slots: []CPUSlot{
				slot(1, 1, 0, 0),
				slot(2, 2, 0, 0),
				slot(3, 3, 0, 0),
				slot(4, 4, 4, 0),
				slot(5, 5, 4, 0),
				slot(6, 6, 4, 0),
				slot(7, 7, 4, 0),
			},
			count: 4,
			want:  []int64{4, 5, 6, 7},
		},
		{
			name: "no L2 module holds the request",
			slots: []CPUSlot{
				slot(1, 1, 0, 0),
				slot(2, 2, 0, 0),
				slot(3, 3, 0, 0),
				slot(4, 4, 4, 0),
				slot(5, 5, 4, 0),
				slot(6, 6, 4, 0),
				slot(7, 7, 4, 0),
			},
			count: 6,
			want:  []int64{4, 5, 6, 7, 1, 2},
		},
		{
			name:  "no L3 domain holds the request",
			slots: append(smtCores(0, []int64{0, 2}), smtCores(100, []int64{100, 102, 104})...),
			count: 8,
			want:  []int64{100, 101, 102, 103, 104, 105, 0, 1},
		},
		{
			name:  "fewer CPUs than the request",
			slots: smtCores(0, []int64{0}),
			count: 4,
			want:  []int64{0, 1},
		},
		{
			name:  "no CPU",
			slots: smtCores(0, []int64{0}),
			count: 0,
			want:  []int64{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, PickCPUs(test.slots, test.count, test.leastLoad))
		})
	}
}

func TestPickCPUsLeastLoad(t *testing.T) {
	// Two L3 domains of one core each. The pick takes the domain with the lower load, not the lower key.
	slots := append(smtCores(0, []int64{0}), smtCores(100, []int64{100})...)
	slots[0].Load = 1000
	slots[1].Load = 1000
	assert.Equal(t, []int64{100, 101}, PickCPUs(slots, 2, true))

	// Without leastLoad, the two domains are equal, and the lower key comes first.
	assert.Equal(t, []int64{0, 1}, PickCPUs(slots, 2, false))
}

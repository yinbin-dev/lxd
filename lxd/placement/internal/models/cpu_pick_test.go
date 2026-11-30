package models

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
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

func TestPickDedicatedKeeping(t *testing.T) {
	// One node with SMT width 2. L3 domain 0 has CPUs 0-7, and L3 domain 8 has CPUs 8-15. Each core is one L2 domain.
	freeCPUs := func(cpus ...int64) []dbCluster.FreeCPU {
		out := make([]dbCluster.FreeCPU, 0, len(cpus))
		for _, cpu := range cpus {
			out = append(out, dbCluster.FreeCPU{
				CPU:         cpu,
				Core:        cpu - cpu%2,
				L2Domain:    cpu - cpu%2,
				CacheDomain: cpu - cpu%8,
			})
		}

		return out
	}

	between := func(first int64, last int64) []int64 {
		var out []int64
		for cpu := first; cpu <= last; cpu++ {
			out = append(out, cpu)
		}

		return out
	}

	tests := []struct {
		name  string
		free  []int64
		held  []int64
		count int64
		want  []int64
	}{
		{
			name:  "an increase keeps the held CPUs and adds in their L3 domain",
			free:  between(0, 13),
			held:  between(0, 3),
			count: 6,
			want:  between(0, 5),
		},
		{
			name:  "a decrease keeps whole held cores",
			free:  between(0, 13),
			held:  between(0, 5),
			count: 2,
			want:  []int64{0, 1},
		},
		{
			name:  "a decrease keeps whole cores before single CPUs",
			free:  between(0, 13),
			held:  []int64{1, 2, 3},
			count: 2,
			want:  []int64{2, 3},
		},
		{
			name:  "a decrease keeps the L3 domain with the most held CPUs",
			free:  between(0, 15),
			held:  []int64{8, 9, 0, 1, 2, 3},
			count: 4,
			want:  between(0, 3),
		},
		{
			name:  "an increase past the held L3 domain fills it, then takes the rest from a different domain",
			free:  append(between(0, 5), between(8, 15)...),
			held:  between(0, 3),
			count: 10,
			want:  append(between(0, 5), between(8, 11)...),
		},
		{
			name:  "an increase in a full held L3 domain takes the rest from a different domain",
			free:  append(between(0, 3), between(8, 15)...),
			held:  between(0, 3),
			count: 6,
			want:  append(between(0, 3), 8, 9),
		},
		{
			name:  "no held CPUs gives the result of PickCPUs",
			free:  between(0, 13),
			count: 4,
			want:  between(8, 11),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, pickDedicatedKeeping(freeCPUs(test.free...), 0, test.count, test.held))
		})
	}
}

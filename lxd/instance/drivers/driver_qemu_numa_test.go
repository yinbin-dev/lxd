package drivers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/shared/osarch"
)

func TestNumaNodeMemory(t *testing.T) {
	tests := []struct {
		name      string
		memSizeMB int64
		vcpus     []int
		pageMB    int64
		want      []int64
	}{
		{name: "Share of the vCPUs", memSizeMB: 12288, vcpus: []int{8, 4}, want: []int64{8192, 4096}},
		{name: "Remainder on the first node", memSizeMB: 1000, vcpus: []int{1, 1, 1}, want: []int64{334, 333, 333}},
		{name: "One node", memSizeMB: 4096, vcpus: []int{3}, want: []int64{4096}},
		{name: "Whole 2 MiB pages", memSizeMB: 1001, vcpus: []int{1, 1, 1}, pageMB: 2, want: []int64{337, 332, 332}},
		{name: "Whole 1 GiB pages", memSizeMB: 12288, vcpus: []int{2, 1}, pageMB: 1024, want: []int64{8192, 4096}},
		{name: "A node without memory", memSizeMB: 2048, vcpus: []int{1, 1}, pageMB: 1024 * 4, want: nil},
		{name: "No node", memSizeMB: 1024, vcpus: nil, want: nil},
		{name: "No vCPU", memSizeMB: 1024, vcpus: []int{0, 0}, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, numaNodeMemory(tt.memSizeMB, tt.vcpus, tt.pageMB))
		})
	}
}

func TestCPUTopologySharedClaimOrder(t *testing.T) {
	d := &qemu{}
	topology, err := d.cpuTopology("12", []dbCluster.NodeCount{
		{NUMANode: 1, Count: 8},
		{NUMANode: 0, Count: 4},
	})
	require.NoError(t, err)

	assert.Equal(t, []uint64{1, 0}, topology.nodeOrder)
	assert.Equal(t, []uint64{0, 1, 2, 3, 4, 5, 6, 7}, topology.nodes[1])
	assert.Equal(t, []uint64{8, 9, 10, 11}, topology.nodes[0])
}

func TestAddCPUMemoryConfigSharedClaim(t *testing.T) {
	d := &qemu{common: common{
		architecture:   osarch.ARCH_64BIT_INTEL_X86,
		expandedConfig: map[string]string{"limits.memory": "12GiB"},
	}}

	topology, err := d.cpuTopology("12", []dbCluster.NodeCount{
		{NUMANode: 1, Count: 8},
		{NUMANode: 0, Count: 4},
	})
	require.NoError(t, err)

	var cfg []cfgSection
	require.NoError(t, d.addCPUMemoryConfig(&cfg, topology, 12))
	config := qemuStringifyCfg(cfg...).String()

	// Guest node 0 is on host node 1, the first node of the claim, with the memory of its 8 vCPUs.
	assert.Contains(t, config, "[object \"mem0\"]\nqom-type = \"memory-backend-memfd\"\nsize = \"8192M\"\npolicy = \"bind\"\nhost-nodes.0 = \"1\"")
	assert.Contains(t, config, "[object \"mem1\"]\nqom-type = \"memory-backend-memfd\"\nsize = \"4096M\"\npolicy = \"bind\"\nhost-nodes.0 = \"0\"")
}

func TestCpusetOf(t *testing.T) {
	assert.Equal(t, "7-7", cpusetOf([]int64{7}))
	assert.Equal(t, "0-0", cpusetOf([]int64{0}))
	assert.Equal(t, "2,3,9", cpusetOf([]int64{2, 3, 9}))
}

package inventory

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/shared/api"
)

// testHost returns a host with nodes NUMA nodes, one socket for each node, coresPerNode cores with SMT 2 in each node,
// one L2 cache for each core, and L3 domains of domainCores cores. Core k has CPUs k and k+total, where total is the
// number of cores.
func testHost(nodes int, coresPerNode int, domainCores int) (*api.ResourcesCPU, map[int64]resources.CPUCacheDomains) {
	total := int64(nodes * coresPerNode)
	cpu := &api.ResourcesCPU{}
	domains := map[int64]resources.CPUCacheDomains{}
	for node := range nodes {
		socket := api.ResourcesCPUSocket{Socket: uint64(node)}
		for c := range coresPerNode {
			core := int64(node*coresPerNode + c)
			socket.Cores = append(socket.Cores, api.ResourcesCPUCore{
				Core: uint64(c),
				Threads: []api.ResourcesCPUThread{
					{ID: core, NUMANode: uint64(node), Online: true},
					{ID: core + total, NUMANode: uint64(node), Online: true},
				},
			})

			first := int64(node*coresPerNode + (c/domainCores)*domainCores)
			var shared []int64
			for k := first; k < first+int64(domainCores); k++ {
				shared = append(shared, k, k+total)
			}

			caches := resources.CPUCacheDomains{
				L2:  []int64{core, core + total},
				LLC: shared,
			}

			domains[core] = caches
			domains[core+total] = caches
		}

		cpu.Sockets = append(cpu.Sockets, socket)
	}

	return cpu, domains
}

// poolsOf returns the CPUs of each pool in classification.
func poolsOf(classification CPUClassification) map[dbCluster.ResourceType][]int64 {
	out := map[dbCluster.ResourceType][]int64{}
	for _, row := range classification.CPUs {
		out[row.Pool] = append(out[row.Pool], row.CPU)
	}

	return out
}

func TestClassifyCPUs(t *testing.T) {
	cpu, domains := testHost(2, 8, 4)
	pools := CPUPoolConfig{dedicatedPercent: 50, overcommit: 150}

	got := ClassifyCPUs(cpu, domains, pools)
	require.True(t, got.TopologyUsable)
	assert.Equal(t, 0, got.Orphans)

	// Core 0 (CPUs 0 and 16) is reserved. Node 0 has 7 complete cores, and 7*50/100 = 3 of them are dedicated: the
	// domain with 4 complete cores (cores 4-7) comes first. Node 1 has 8 cores, and 4 are dedicated: one full domain.
	assert.Equal(t, map[dbCluster.ResourceType][]int64{
		dbCluster.ResourceTypeCPUReserved:  {0, 16},
		dbCluster.ResourceTypeCPUDedicated: {4, 5, 6, 8, 9, 10, 11, 20, 21, 22, 24, 25, 26, 27},
		dbCluster.ResourceTypeCPUShared:    {1, 2, 3, 7, 12, 13, 14, 15, 17, 18, 19, 23, 28, 29, 30, 31},
	}, poolsOf(got))

	assert.Equal(t, []dbCluster.InventoryRow{
		{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa0", NUMANode: 0, Capacity: 8, Overcommit: 150},
		{ResourceType: dbCluster.ResourceTypeCPUShared, GroupKey: "numa1", NUMANode: 1, Capacity: 8, Overcommit: 150},
	}, got.Shared)

	// The keys of a core and of a cache domain are their lowest CPU numbers.
	for _, row := range got.CPUs {
		if row.CPU == 21 {
			assert.Equal(t, int64(5), row.Core)
			assert.Equal(t, int64(5), row.L2Domain)
			assert.Equal(t, int64(4), row.CacheDomain)
		}
	}
}

func TestClassifyCPUsUnalignedExclude(t *testing.T) {
	cpu, domains := testHost(2, 8, 4)
	pools := CPUPoolConfig{excluded: []int64{1, 2}, dedicatedPercent: 50, overcommit: 100}

	got := ClassifyCPUs(cpu, domains, pools)

	// CPUs 17 and 18 lose their siblings. They go to the shared pool, and the dedicated pool stays whole-core.
	assert.Equal(t, 2, got.Orphans)
	result := poolsOf(got)
	assert.Equal(t, []int64{1, 2}, result[dbCluster.ResourceTypeCPUExcluded])
	assert.Contains(t, result[dbCluster.ResourceTypeCPUShared], int64(17))
	assert.Contains(t, result[dbCluster.ResourceTypeCPUShared], int64(18))
	for _, row := range got.CPUs {
		if row.Pool == dbCluster.ResourceTypeCPUDedicated {
			assert.NotContains(t, []int64{1, 2, 17, 18}, row.CPU)
		}
	}
}

func TestClassifyCPUsNoTopology(t *testing.T) {
	// One socket reports one core that holds all 8 threads.
	core := api.ResourcesCPUCore{}
	for id := range int64(8) {
		core.Threads = append(core.Threads, api.ResourcesCPUThread{ID: id, Online: true})
	}

	cpu := &api.ResourcesCPU{Sockets: []api.ResourcesCPUSocket{{Cores: []api.ResourcesCPUCore{core}}}}

	got := ClassifyCPUs(cpu, nil, CPUPoolConfig{dedicatedPercent: 50, overcommit: 100})
	assert.False(t, got.TopologyUsable)

	// Each thread is its own core. 8 CPUs is less than the reserve threshold, so no CPU is reserved.
	result := poolsOf(got)
	assert.Equal(t, []int64{0, 1, 2, 3}, result[dbCluster.ResourceTypeCPUDedicated])
	assert.Equal(t, []int64{4, 5, 6, 7}, result[dbCluster.ResourceTypeCPUShared])
	for _, row := range got.CPUs {
		assert.Equal(t, row.CPU, row.Core)
		assert.Equal(t, int64(0), row.CacheDomain)
	}
}

func TestClassifyCPUsReservedPoolIsOneCPUWithoutTopology(t *testing.T) {
	core := api.ResourcesCPUCore{}
	for id := range int64(16) {
		core.Threads = append(core.Threads, api.ResourcesCPUThread{ID: id, Online: true})
	}

	cpu := &api.ResourcesCPU{Sockets: []api.ResourcesCPUSocket{{Cores: []api.ResourcesCPUCore{core}}}}

	got := ClassifyCPUs(cpu, nil, CPUPoolConfig{dedicatedPercent: 50, overcommit: 100})
	assert.Equal(t, []int64{0}, poolsOf(got)[dbCluster.ResourceTypeCPUReserved])
}

func TestClassifyCPUsSkipsOfflineAndIsolated(t *testing.T) {
	cpu, domains := testHost(1, 4, 4)
	cpu.Sockets[0].Cores[3].Threads[1].Online = false  // CPU 7
	cpu.Sockets[0].Cores[2].Threads[0].Isolated = true // CPU 2

	got := ClassifyCPUs(cpu, domains, CPUPoolConfig{dedicatedPercent: 100, overcommit: 100})

	result := poolsOf(got)
	assert.NotContains(t, result[dbCluster.ResourceTypeCPUDedicated], int64(7))
	assert.Equal(t, []int64{2}, result[dbCluster.ResourceTypeCPUExcluded])
	assert.Len(t, got.CPUs, 7)
}

func TestClassifyCPUsIntegerSplit(t *testing.T) {
	cpu, domains := testHost(1, 100, 100)
	got := ClassifyCPUs(cpu, domains, CPUPoolConfig{excluded: []int64{0, 100}, dedicatedPercent: 29, overcommit: 100})

	// Core 0 is excluded and core 1 is reserved, which leaves 98 complete cores. 98*29/100 rounds down to 28.
	assert.Len(t, poolsOf(got)[dbCluster.ResourceTypeCPUDedicated], 2*28)
}

// moduleHost returns a host with one NUMA node, cores cores without SMT, L2 modules of moduleCores cores, and one L3
// domain. Core k has CPU k.
func moduleHost(cores int, moduleCores int) (*api.ResourcesCPU, map[int64]resources.CPUCacheDomains) {
	cpu := &api.ResourcesCPU{}
	domains := map[int64]resources.CPUCacheDomains{}
	socket := api.ResourcesCPUSocket{}
	all := make([]int64, 0, cores)
	for c := range cores {
		all = append(all, int64(c))
	}

	for c := range cores {
		socket.Cores = append(socket.Cores, api.ResourcesCPUCore{
			Core: uint64(c),
			Threads: []api.ResourcesCPUThread{
				{
					ID:     int64(c),
					Online: true,
				},
			},
		})

		first := c / moduleCores * moduleCores
		var module []int64
		for k := first; k < first+moduleCores; k++ {
			module = append(module, int64(k))
		}

		domains[int64(c)] = resources.CPUCacheDomains{
			L2:  module,
			LLC: all,
		}
	}

	cpu.Sockets = append(cpu.Sockets, socket)
	return cpu, domains
}

func TestClassifyCPUsKeepsL2ModulesWhole(t *testing.T) {
	// 12 cores in modules of 4, and a target of 6 dedicated cores. The first module fits. The second module does
	// not fit, thus the dedicated pool ends with 4 cores.
	cpu, domains := moduleHost(12, 4)
	got := ClassifyCPUs(cpu, domains, CPUPoolConfig{dedicatedPercent: 50, overcommit: 100})

	assert.Equal(t, map[dbCluster.ResourceType][]int64{
		dbCluster.ResourceTypeCPUDedicated: {0, 1, 2, 3},
		dbCluster.ResourceTypeCPUShared:    {4, 5, 6, 7, 8, 9, 10, 11},
	}, poolsOf(got))

	for _, row := range got.CPUs {
		assert.Equal(t, row.CPU/4*4, row.L2Domain)
		assert.Equal(t, int64(0), row.CacheDomain)
	}
}

func TestClassifyCPUsL2DomainsThatDoNotNest(t *testing.T) {
	// The L2 cache of each core spans two L3 domains. Each core is then its own L2 domain.
	cpu, domains := moduleHost(8, 4)
	for id, caches := range domains {
		caches.LLC = []int64{id / 2 * 2, id/2*2 + 1}
		domains[id] = caches
	}

	got := ClassifyCPUs(cpu, domains, CPUPoolConfig{dedicatedPercent: 50, overcommit: 100})
	for _, row := range got.CPUs {
		assert.Equal(t, row.Core, row.L2Domain)
		assert.Equal(t, row.CPU/2*2, row.CacheDomain)
	}
}

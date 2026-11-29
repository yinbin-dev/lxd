package inventory

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/shared/api"
)

// reservedPoolThreshold is the number of CPUs that are not excluded from which LXD reserves one whole core for itself.
const reservedPoolThreshold = 16

// CPUClassification is the division of the CPUs of a member into the four pools.
type CPUClassification struct {
	// CPUs has one row for each online CPU, by CPU number.
	CPUs []dbCluster.CPURow

	// Shared has one cpu_shared inventory row for each NUMA node.
	Shared []dbCluster.InventoryRow

	// Orphans is the number of CPUs that went to the shared pool because their physical core is only partly available.
	Orphans int

	// TopologyUsable is false when the host reports no usable core topology, and LXD used an SMT width of 1.
	TopologyUsable bool
}

// classifiedThread is an online CPU with the keys that the classification gives it.
type classifiedThread struct {
	id          int64
	numaNode    int64
	core        int64
	l2Domain    int64
	cacheDomain int64
}

// ClassifyCPUs divides the online CPUs of cpu into the excluded, reserved, dedicated, and shared pools.
// cacheDomains gives, for each CPU, the CPUs that share its L2 cache and its last-level cache. A CPU without a
// last-level cache uses its full NUMA node as its L3 domain, and a CPU without an L2 cache uses its core as its L2
// domain. LXD treats an isolated CPU as an excluded CPU, because the balancer never uses it.
func ClassifyCPUs(cpu *api.ResourcesCPU, cacheDomains map[int64]resources.CPUCacheDomains, pools CPUPoolConfig) CPUClassification {
	result := CPUClassification{TopologyUsable: true}

	// The physical core of each online thread. A socket that reports one core with more than 2 threads has no usable
	// core topology, because lxd/resources changes a missing core_id to 0.
	coreOf := map[int64]string{}
	var threads []api.ResourcesCPUThread
	for _, socket := range cpu.Sockets {
		if len(socket.Cores) == 1 && len(socket.Cores[0].Threads) > 2 {
			result.TopologyUsable = false
		}

		for _, core := range socket.Cores {
			for _, thread := range core.Threads {
				if !thread.Online {
					continue
				}

				coreOf[thread.ID] = fmt.Sprintf("%d_%d_%d", socket.Socket, core.Die, core.Core)
				threads = append(threads, thread)
			}
		}
	}

	if !result.TopologyUsable {
		for _, thread := range threads {
			coreOf[thread.ID] = fmt.Sprintf("thread_%d", thread.ID)
		}
	}

	slices.SortFunc(threads, func(a api.ResourcesCPUThread, b api.ResourcesCPUThread) int { return cmp.Compare(a.ID, b.ID) })

	// The key of a core and of a cache domain is its lowest CPU number.
	numaOf := map[int64]int64{}
	coreKey := map[string]int64{}
	nodeKey := map[int64]int64{}
	for _, thread := range threads {
		numaOf[thread.ID] = int64(thread.NUMANode)

		key, ok := coreKey[coreOf[thread.ID]]
		if !ok || thread.ID < key {
			coreKey[coreOf[thread.ID]] = thread.ID
		}

		key, ok = nodeKey[int64(thread.NUMANode)]
		if !ok || thread.ID < key {
			nodeKey[int64(thread.NUMANode)] = thread.ID
		}
	}

	// domainKey returns the lowest online CPU of shared on numaNode, or fallback when shared has none.
	domainKey := func(shared []int64, numaNode int64, fallback int64) int64 {
		key := int64(-1)
		for _, sibling := range shared {
			siblingNode, online := numaOf[sibling]
			if online && siblingNode == numaNode && (key < 0 || sibling < key) {
				key = sibling
			}
		}

		if key < 0 {
			return fallback
		}

		return key
	}

	classified := make([]classifiedThread, 0, len(threads))
	for _, thread := range threads {
		numaNode := int64(thread.NUMANode)
		core := coreKey[coreOf[thread.ID]]
		caches := cacheDomains[thread.ID]
		classified = append(classified, classifiedThread{
			id:          thread.ID,
			numaNode:    numaNode,
			core:        core,
			l2Domain:    domainKey(caches.L2, numaNode, core),
			cacheDomain: domainKey(caches.LLC, numaNode, nodeKey[numaNode]),
		})
	}

	nestL2Domains(classified)

	excluded := map[int64]bool{}
	for _, id := range pools.excluded {
		excluded[id] = true
	}

	for _, thread := range threads {
		if thread.Isolated {
			excluded[thread.ID] = true
		}
	}

	// The threads of each core, and the threads of each core that are not excluded.
	coreThreads := map[int64][]classifiedThread{}
	remaining := map[int64][]classifiedThread{}
	remainingCount := 0
	for _, thread := range classified {
		coreThreads[thread.core] = append(coreThreads[thread.core], thread)
		if !excluded[thread.id] {
			remaining[thread.core] = append(remaining[thread.core], thread)
			remainingCount++
		}
	}

	// The reserved pool is the first core that is wholly available, when the member has sufficient CPUs.
	reservedCore := int64(-1)
	if remainingCount >= reservedPoolThreshold {
		for _, core := range slices.Sorted(maps.Keys(remaining)) {
			if len(remaining[core]) == len(coreThreads[core]) {
				reservedCore = core
				break
			}
		}
	}

	pool := map[int64]dbCluster.ResourceType{}
	for id := range excluded {
		pool[id] = dbCluster.ResourceTypeCPUExcluded
	}

	// A core with an excluded thread is incomplete. Its remaining threads go to the shared pool.
	completeByNode := map[int64][]int64{}
	for _, core := range slices.Sorted(maps.Keys(remaining)) {
		if core == reservedCore {
			for _, thread := range remaining[core] {
				pool[thread.id] = dbCluster.ResourceTypeCPUReserved
			}

			continue
		}

		if len(remaining[core]) < len(coreThreads[core]) {
			for _, thread := range remaining[core] {
				pool[thread.id] = dbCluster.ResourceTypeCPUShared
				result.Orphans++
			}

			continue
		}

		numaNode := remaining[core][0].numaNode
		completeByNode[numaNode] = append(completeByNode[numaNode], core)
	}

	// In each NUMA node, the unit of the division is the complete cores of one L2 domain. Thus, the two pools never
	// share an L2 cache. The dedicated pool gets whole L3 domains first: the L3 domains with the most complete cores,
	// then the lowest key. In an L3 domain, the units with the most cores come first, then the lowest key. The pool
	// takes whole units while they fit. dedicated_pct is a whole percentage, and the division rounds down.
	for _, numaNode := range slices.Sorted(maps.Keys(completeByNode)) {
		cores := completeByNode[numaNode]
		dedicatedCount := len(cores) * int(pools.dedicatedPercent) / 100

		domainUnits := map[int64]map[int64][]int64{}
		domainCores := map[int64]int{}
		for _, core := range cores {
			thread := coreThreads[core][0]
			if domainUnits[thread.cacheDomain] == nil {
				domainUnits[thread.cacheDomain] = map[int64][]int64{}
			}

			domainUnits[thread.cacheDomain][thread.l2Domain] = append(domainUnits[thread.cacheDomain][thread.l2Domain], core)
			domainCores[thread.cacheDomain]++
		}

		domains := slices.Collect(maps.Keys(domainUnits))
		slices.SortFunc(domains, func(a int64, b int64) int {
			return cmp.Or(cmp.Compare(domainCores[b], domainCores[a]), cmp.Compare(a, b))
		})

		var ordered [][]int64
		for _, domain := range domains {
			units := domainUnits[domain]
			keys := slices.Collect(maps.Keys(units))
			slices.SortFunc(keys, func(a int64, b int64) int {
				return cmp.Or(cmp.Compare(len(units[b]), len(units[a])), cmp.Compare(a, b))
			})

			for _, key := range keys {
				ordered = append(ordered, units[key])
			}
		}

		// The dedicated pool of the node ends at the first unit that does not fit.
		taken := 0
		full := false
		for _, unit := range ordered {
			resourceType := dbCluster.ResourceTypeCPUShared
			if !full && taken+len(unit) <= dedicatedCount {
				resourceType = dbCluster.ResourceTypeCPUDedicated
				taken += len(unit)
			} else {
				full = true
			}

			for _, core := range unit {
				for _, thread := range coreThreads[core] {
					pool[thread.id] = resourceType
				}
			}
		}
	}

	sharedByNode := map[int64]int64{}
	for _, thread := range classified {
		sharedByNode[thread.numaNode] += 0
		if pool[thread.id] == dbCluster.ResourceTypeCPUShared {
			sharedByNode[thread.numaNode]++
		}

		result.CPUs = append(result.CPUs, dbCluster.CPURow{
			CPU:         thread.id,
			Core:        thread.core,
			L2Domain:    thread.l2Domain,
			CacheDomain: thread.cacheDomain,
			NUMANode:    thread.numaNode,
			Pool:        pool[thread.id],
		})
	}

	for _, numaNode := range slices.Sorted(maps.Keys(sharedByNode)) {
		result.Shared = append(result.Shared, dbCluster.InventoryRow{
			ResourceType: dbCluster.ResourceTypeCPUShared,
			GroupKey:     fmt.Sprintf("numa%d", numaNode),
			NUMANode:     numaNode,
			Capacity:     sharedByNode[numaNode],
			Overcommit:   pools.overcommit,
		})
	}

	return result
}

// nestL2Domains makes each core of a NUMA node its own L2 domain when the cache levels of the node do not nest: a core
// with threads in more than one L2 domain, or an L2 domain with threads in more than one L3 domain.
func nestL2Domains(threads []classifiedThread) {
	coreL2 := map[int64]int64{}
	l2Cache := map[int64]int64{}
	nested := map[int64]bool{}
	for _, thread := range threads {
		nested[thread.numaNode] = true
	}

	for _, thread := range threads {
		l2, ok := coreL2[thread.core]
		if ok && l2 != thread.l2Domain {
			nested[thread.numaNode] = false
		}

		coreL2[thread.core] = thread.l2Domain

		cache, ok := l2Cache[thread.l2Domain]
		if ok && cache != thread.cacheDomain {
			nested[thread.numaNode] = false
		}

		l2Cache[thread.l2Domain] = thread.cacheDomain
	}

	for i := range threads {
		if !nested[threads[i].numaNode] {
			threads[i].l2Domain = threads[i].core
		}
	}
}

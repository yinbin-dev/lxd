package resources

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// cpuEntryName matches the sysfs directory of one CPU.
var cpuEntryName = regexp.MustCompile(`^cpu[0-9]+$`)

// CPUCacheDomains is the CPUs that share the caches of one CPU.
type CPUCacheDomains struct {
	// L2 is the CPUs that share the level-2 data or unified cache, or nil when the CPU has no such cache.
	L2 []int64

	// LLC is the CPUs that share the last-level cache: the data or unified cache with the highest level.
	LLC []int64
}

// GetCPUCacheDomains returns, for each CPU with cache data in sysfs, the CPUs that share its L2 cache and its
// last-level cache. A CPU without cache data has no entry.
func GetCPUCacheDomains() (map[int64]CPUCacheDomains, error) {
	entries, err := os.ReadDir(sysDevicesCPU)
	if err != nil {
		return nil, fmt.Errorf("Failed listing %q: %w", sysDevicesCPU, err)
	}

	domains := map[int64]CPUCacheDomains{}
	for _, entry := range entries {
		if !cpuEntryName.MatchString(entry.Name()) {
			continue
		}

		var cpu int64
		_, err := fmt.Sscanf(entry.Name(), "cpu%d", &cpu)
		if err != nil {
			continue
		}

		caches, err := cpuCacheDomains(filepath.Join(sysDevicesCPU, entry.Name(), "cache"))
		if err != nil {
			return nil, err
		}

		if caches.LLC != nil {
			domains[cpu] = caches
		}
	}

	return domains, nil
}

// cpuCacheDomains returns the shared_cpu_list of the level-2 data or unified cache in cachePath, and of the data or
// unified cache with the highest level. The two lists are nil when cachePath has no such cache. It skips a cache index
// that it cannot read.
func cpuCacheDomains(cachePath string) (CPUCacheDomains, error) {
	if !pathExists(cachePath) {
		return CPUCacheDomains{}, nil
	}

	indexes, err := os.ReadDir(cachePath)
	if err != nil {
		return CPUCacheDomains{}, fmt.Errorf("Failed listing %q: %w", cachePath, err)
	}

	var domains CPUCacheDomains
	bestLevel := uint64(0)
	for _, index := range indexes {
		indexPath := filepath.Join(cachePath, index.Name())
		if !strings.HasPrefix(index.Name(), "index") || !pathExists(filepath.Join(indexPath, "shared_cpu_list")) {
			continue
		}

		cacheType, err := os.ReadFile(filepath.Join(indexPath, "type"))
		if err != nil {
			continue
		}

		switch strings.TrimSpace(string(cacheType)) {
		case "Data", "Unified":
		default:
			continue
		}

		level, err := readUint(filepath.Join(indexPath, "level"))
		if err != nil {
			continue
		}

		content, err := os.ReadFile(filepath.Join(indexPath, "shared_cpu_list"))
		if err != nil {
			continue
		}

		cpus, err := parseRangedListToInt64Slice(strings.TrimSpace(string(content)))
		if err != nil {
			continue
		}

		if level == 2 {
			domains.L2 = cpus
		}

		if level > bestLevel {
			bestLevel = level
			domains.LLC = cpus
		}
	}

	return domains, nil
}

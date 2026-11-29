package resources

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addCacheEntry creates one cache index entry of a CPU in sysfs.
func addCacheEntry(t *testing.T, sysDir string, cpu string, index string, level string, cacheType string, shared string) {
	t.Helper()
	base := filepath.Join(sysDir, cpu, "cache", index)
	writeSysFile(t, base, "level", level+"\n")
	writeSysFile(t, base, "type", cacheType+"\n")
	writeSysFile(t, base, "shared_cpu_list", shared+"\n")
}

func TestGetCPUCacheDomains(t *testing.T) {
	sysDir := t.TempDir()
	origCPU := sysDevicesCPU
	t.Cleanup(func() { sysDevicesCPU = origCPU })
	sysDevicesCPU = sysDir

	// CPU 0: an L1 instruction cache, an L2 data cache, and an L3 unified cache.
	addCacheEntry(t, sysDir, "cpu0", "index0", "1", "Instruction", "0,2")
	addCacheEntry(t, sysDir, "cpu0", "index1", "2", "Data", "0,2")
	addCacheEntry(t, sysDir, "cpu0", "index2", "3", "Unified", "0-3")
	// CPU 1: only an L2 unified cache.
	addCacheEntry(t, sysDir, "cpu1", "index0", "2", "Unified", "1,3")
	// CPU 1: an L3 cache index that cannot be read is skipped.
	addCacheEntry(t, sysDir, "cpu1", "index1", "three", "Unified", "0-3")
	addCacheEntry(t, sysDir, "cpu1", "index2", "3", "Unified", "0-3,x")
	// CPU 2: no cache data. A non-CPU entry is ignored.
	writeSysFile(t, filepath.Join(sysDir, "cpu2"), "online", "1\n")
	writeSysFile(t, filepath.Join(sysDir, "cpufreq"), "boost", "1\n")

	domains, err := GetCPUCacheDomains()
	require.NoError(t, err)
	assert.Equal(t, map[int64]CPUCacheDomains{
		0: {
			L2:  []int64{0, 2},
			LLC: []int64{0, 1, 2, 3},
		},
		1: {
			L2:  []int64{1, 3},
			LLC: []int64{1, 3},
		},
	}, domains)
}

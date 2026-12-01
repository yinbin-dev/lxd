package drivers

import (
	"net/http"
	"strconv"

	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

// CheckLiveVMCPUChange returns an error when a running VM cannot apply the change of its CPU keys from oldConfig to
// newConfig live. It checks the rules that do not depend on the host: limits.cpu.pool and limits.cpu.nodes cannot
// change, and limits.cpu cannot change to or from a cpuset. With capability placement, limits.cpu cannot change,
// because the CPU claim of the VM gives it a fixed CPU topology.
func CheckLiveVMCPUChange(oldConfig map[string]string, newConfig map[string]string) error {
	for _, key := range []string{"limits.cpu.pool", "limits.cpu.nodes"} {
		if oldConfig[key] != newConfig[key] {
			return api.StatusErrorf(http.StatusBadRequest, "Key %q cannot be updated when VM is running", key)
		}
	}

	oldValue := oldConfig["limits.cpu"]
	newValue := newConfig["limits.cpu"]
	if oldValue == newValue {
		return nil
	}

	if oldValue != "" {
		_, err := strconv.Atoi(oldValue)
		if err != nil {
			return api.StatusErrorf(http.StatusBadRequest, "Cannot update key %q when using CPU pinning and the VM is running", "limits.cpu")
		}
	}

	if newValue != "" {
		_, err := strconv.Atoi(newValue)
		if err != nil {
			return api.StatusErrorf(http.StatusBadRequest, "Cannot change CPU pinning when VM is running")
		}
	}

	if features.IsEnabled(features.CapabilityPlacement) {
		return api.StatusErrorf(http.StatusBadRequest, "Key %q cannot be updated when VM is running with capability placement, stop the instance first", "limits.cpu")
	}

	return nil
}

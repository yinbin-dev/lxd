package instancetype

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/shared/features"
)

func TestConfigKeyCheckerMicroVM(t *testing.T) {
	tests := []struct {
		key   string
		valid bool
	}{
		// Valid keys for MicroVM (from Any)
		{"limits.cpu", true},
		{"limits.memory", true},
		{"security.protection.delete", true},
		{"raw.apparmor", true},
		{"user.my-key", true},
		{"environment.MY_VAR", true},

		// VM-only keys must not be valid for MicroVM (no inheritance from VM)
		{"agent.nic_config", false},
		{"raw.qemu", false},
		{"raw.qemu.conf", false},
		{"boot.mode", false},
		{"boot.debug_edk2", false},
		{"security.agent.metrics", false},
		{"security.sev", false},
		{"limits.max_bus_ports", false},

		// Container-only keys must not be valid for MicroVM
		{"raw.lxc", false},
		{"raw.seccomp", false},
		{"security.nesting", false},
		{"security.privileged", false},
		{"security.protection.shift", false},

		// Unknown / random keys
		{"invalid.key", false},
		{"random_config_key", false},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			_, err := ConfigKeyChecker(tt.key, MicroVM)
			if tt.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

func TestLimitsCPUEvenCount(t *testing.T) {
	checker, err := ConfigKeyChecker("limits.cpu", Any)
	if err != nil {
		t.Fatal(err)
	}

	// Without the feature preview, each count is valid.
	assert.NoError(t, checker("3"))

	features.EnableForTest(t, features.CapabilityPlacement)
	tests := []struct {
		value string
		valid bool
	}{
		{"", true},
		{"2", true},
		{"4", true},
		{"1", false},
		{"3", false},
		{"0-2", true},
		{"0,2,4", true},
		{"x", false},
	}

	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			err := checker(test.value)
			if test.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

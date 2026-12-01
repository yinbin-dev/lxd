package drivers

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/shared/features"
)

func TestCheckLiveVMCPUChange(t *testing.T) {
	tests := []struct {
		name      string
		oldConfig map[string]string
		newConfig map[string]string
		wantErr   string
	}{
		{
			name:      "No CPU key changes",
			oldConfig: map[string]string{"limits.cpu": "4", "limits.memory": "1GiB"},
			newConfig: map[string]string{"limits.cpu": "4", "limits.memory": "2GiB"},
		},
		{
			name:      "A count increases",
			oldConfig: map[string]string{"limits.cpu": "4"},
			newConfig: map[string]string{"limits.cpu": "8"},
		},
		{
			name:      "A count is set for the first time",
			oldConfig: map[string]string{},
			newConfig: map[string]string{"limits.cpu": "2"},
		},
		{
			name:      "The pool changes",
			oldConfig: map[string]string{"limits.cpu": "4"},
			newConfig: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"},
			wantErr:   `Key "limits.cpu.pool" cannot be updated when VM is running`,
		},
		{
			name:      "The nodes change",
			oldConfig: map[string]string{"limits.cpu": "4", "limits.cpu.nodes": "0"},
			newConfig: map[string]string{"limits.cpu": "4", "limits.cpu.nodes": "1"},
			wantErr:   `Key "limits.cpu.nodes" cannot be updated when VM is running`,
		},
		{
			name:      "A cpuset changes to a count",
			oldConfig: map[string]string{"limits.cpu": "0-3"},
			newConfig: map[string]string{"limits.cpu": "4"},
			wantErr:   `Cannot update key "limits.cpu" when using CPU pinning and the VM is running`,
		},
		{
			name:      "A count changes to a cpuset",
			oldConfig: map[string]string{"limits.cpu": "4"},
			newConfig: map[string]string{"limits.cpu": "0-3"},
			wantErr:   "Cannot change CPU pinning when VM is running",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := CheckLiveVMCPUChange(test.oldConfig, test.newConfig)

			// With capability placement, each change of limits.cpu fails.
			if features.IsEnabled(features.CapabilityPlacement) && test.oldConfig["limits.cpu"] != test.newConfig["limits.cpu"] && test.wantErr == "" {
				assert.ErrorContains(t, err, "with capability placement")
				return
			}

			if test.wantErr == "" {
				assert.NoError(t, err)
				return
			}

			assert.EqualError(t, err, test.wantErr)
		})
	}
}

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
)

func TestMoveTargetRequirement(t *testing.T) {
	expandedConfig := map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"}
	expandedDevices := deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "physical"}}

	tests := []struct {
		name        string
		targetArgs  *db.InstanceArgs
		wantPool    string
		wantCount   int64
		wantDevices []string
	}{
		{
			name:        "Without target arguments, the current config applies",
			wantPool:    placement.CPUPoolDedicated,
			wantCount:   2,
			wantDevices: []string{"gpu0"},
		},
		{
			name: "The request config and the profiles of the target project apply",
			targetArgs: &db.InstanceArgs{
				Config:  map[string]string{"limits.cpu": "6"},
				Devices: deviceConfig.Devices{},
				Profiles: []api.Profile{{
					Name:    "default",
					Config:  map[string]string{"limits.cpu": "4", "limits.cpu.pool": "shared"},
					Devices: map[string]map[string]string{},
				}},
			},
			wantPool:  placement.CPUPoolShared,
			wantCount: 6,
		},
		{
			name: "A device of a target profile applies",
			targetArgs: &db.InstanceArgs{
				Config:  map[string]string{},
				Devices: deviceConfig.Devices{},
				Profiles: []api.Profile{{
					Name:    "gpu",
					Config:  map[string]string{},
					Devices: map[string]map[string]string{"gpu1": {"type": "gpu", "gputype": "physical"}},
				}},
			},
			wantDevices: []string{"gpu1"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requirement, err := moveTargetRequirement(instancetype.Container, expandedConfig, expandedDevices, nil, test.targetArgs)
			require.NoError(t, err)
			assert.Equal(t, test.wantPool, requirement.CPUPool)
			assert.Equal(t, test.wantCount, requirement.CPUCount)

			devices := []string{}
			for _, device := range requirement.Devices {
				devices = append(devices, device.Device)
			}

			assert.ElementsMatch(t, test.wantDevices, devices)
		})
	}
}

//go:build cgo && !armhf && !arm && !arm32

package cdi

import (
	"testing"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockMIGDevice returns a MIG device handle that reports the given identity.
func mockMIGDevice(uuid string, gi int, ci int) *mock.Device {
	return &mock.Device{
		GetGpuInstanceIdFunc:     func() (int, nvml.Return) { return gi, nvml.SUCCESS },
		GetComputeInstanceIdFunc: func() (int, nvml.Return) { return ci, nvml.SUCCESS },
		GetUUIDFunc:              func() (string, nvml.Return) { return uuid, nvml.SUCCESS },
	}
}

// mockGPU returns a GPU in the given MIG mode. A nil entry in slots is an empty MIG device slot.
func mockGPU(mode int, modeRet nvml.Return, slots ...*mock.Device) *mock.Device {
	return &mock.Device{
		GetMigModeFunc:           func() (int, int, nvml.Return) { return mode, mode, modeRet },
		GetMaxMigDeviceCountFunc: func() (int, nvml.Return) { return len(slots), nvml.SUCCESS },
		GetMigDeviceHandleByIndexFunc: func(i int) (nvml.Device, nvml.Return) {
			if slots[i] == nil {
				return nil, nvml.ERROR_NOT_FOUND
			}

			return slots[i], nvml.SUCCESS
		},
	}
}

func TestListMIGDevices(t *testing.T) {
	tests := []struct {
		name        string
		gpu         *mock.Device
		wantEnabled bool
		wantDevices []MIGDevice
		wantErr     bool
	}{
		{
			name: "MIG not supported",
			gpu:  mockGPU(0, nvml.ERROR_NOT_SUPPORTED),
		},
		{
			name: "MIG disabled",
			gpu:  mockGPU(nvml.DEVICE_MIG_DISABLE, nvml.SUCCESS),
		},
		{
			name:        "MIG enabled without MIG devices",
			gpu:         mockGPU(nvml.DEVICE_MIG_ENABLE, nvml.SUCCESS, nil, nil),
			wantEnabled: true,
		},
		{
			name: "MIG enabled with an empty slot between devices",
			gpu: mockGPU(nvml.DEVICE_MIG_ENABLE, nvml.SUCCESS,
				mockMIGDevice("MIG-a", 1, 0),
				nil,
				mockMIGDevice("MIG-b", 2, 0),
			),
			wantEnabled: true,
			wantDevices: []MIGDevice{
				{
					UUID: "MIG-a",
					GI:   1,
					CI:   0,
				},
				{
					UUID: "MIG-b",
					GI:   2,
					CI:   0,
				},
			},
		},
		{
			name:    "MIG mode query fails",
			gpu:     mockGPU(0, nvml.ERROR_UNKNOWN),
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			enabled, devices, err := listMIGDevices(test.gpu, "0000:41:00.0", nil)
			if test.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.wantEnabled, enabled)
			assert.Equal(t, test.wantDevices, devices)
		})
	}
}

func TestListMIGDevicesMatch(t *testing.T) {
	// The UUID of a sibling that does not match is not read, so its failure does not fail the lookup.
	failing := &mock.Device{
		GetGpuInstanceIdFunc:     func() (int, nvml.Return) { return 1, nvml.SUCCESS },
		GetComputeInstanceIdFunc: func() (int, nvml.Return) { return 0, nvml.SUCCESS },
		GetUUIDFunc:              func() (string, nvml.Return) { return "", nvml.ERROR_UNKNOWN },
	}

	gpu := mockGPU(nvml.DEVICE_MIG_ENABLE, nvml.SUCCESS, failing, mockMIGDevice("MIG-b", 2, 0), mockMIGDevice("MIG-c", 3, 0))
	enabled, devices, err := listMIGDevices(gpu, "0000:41:00.0", func(gi int, ci int) bool { return gi == 2 && ci == 0 })
	require.NoError(t, err)
	assert.True(t, enabled)
	assert.Equal(t, []MIGDevice{{UUID: "MIG-b", GI: 2, CI: 0}}, devices)
}

//go:build cgo && !armhf && !arm && !arm32

package cdi

import (
	"fmt"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
)

// MIGDeviceUUID returns the NVML UUID of the MIG device that matches the given GPU instance
// ID (gi) and compute instance ID (ci) on the GPU at the specified PCI address.
// The returned UUID is in the format "MIG-GPU-<uuid>/<gi>/<ci>" as reported by NVML,
// and is suitable for use as the UUID part of a "nvidia.com/mig=<uuid>" CDI identifier.
//
// Concurrent calls are safe, go-nvml functions are mutex-protected.
func MIGDeviceUUID(pciAddress string, gi, ci int) (string, error) {
	ret := nvml.Init()
	if ret != nvml.SUCCESS {
		return "", fmt.Errorf("Failed initializing NVML: %v", ret)
	}

	defer func() { _ = nvml.Shutdown() }()

	device, ret := nvml.DeviceGetHandleByPciBusId(pciAddress)
	if ret != nvml.SUCCESS {
		return "", fmt.Errorf("Failed getting GPU handle for PCI address %q: %v", pciAddress, ret)
	}

	// Only the MIG device with gi and ci needs its UUID, so the list stops there.
	enabled, devices, err := listMIGDevices(device, pciAddress, func(deviceGI int, deviceCI int) bool {
		return deviceGI == gi && deviceCI == ci
	})
	if err != nil {
		return "", err
	}

	if !enabled {
		return "", fmt.Errorf("MIG mode is not enabled on GPU at %q", pciAddress)
	}

	for _, migDevice := range devices {
		if migDevice.GI == gi && migDevice.CI == ci {
			return migDevice.UUID, nil
		}
	}

	return "", fmt.Errorf("No MIG device with gi=%d ci=%d found on GPU at %q", gi, ci, pciAddress)
}

// ListMIGDevices returns whether MIG mode is enabled on the GPU at the specified PCI address,
// and the MIG devices of that GPU.
//
// Concurrent calls are safe, go-nvml functions are mutex-protected.
func ListMIGDevices(pciAddress string) (enabled bool, devices []MIGDevice, err error) {
	ret := nvml.Init()
	if ret != nvml.SUCCESS {
		return false, nil, fmt.Errorf("Failed initializing NVML: %v", ret)
	}

	defer func() { _ = nvml.Shutdown() }()

	device, ret := nvml.DeviceGetHandleByPciBusId(pciAddress)
	if ret != nvml.SUCCESS {
		return false, nil, fmt.Errorf("Failed getting GPU handle for PCI address %q: %v", pciAddress, ret)
	}

	return listMIGDevices(device, pciAddress, nil)
}

// listMIGDevices returns whether MIG mode is enabled on the GPU, and the MIG devices of that GPU.
func listMIGDevices(device nvml.Device, pciAddress string, match func(gi int, ci int) bool) (enabled bool, devices []MIGDevice, err error) {
	currentMode, _, ret := device.GetMigMode()
	if ret == nvml.ERROR_NOT_SUPPORTED {
		return false, nil, nil
	}

	if ret != nvml.SUCCESS {
		return false, nil, fmt.Errorf("Failed getting MIG mode for GPU at %q: %v", pciAddress, ret)
	}

	if currentMode != nvml.DEVICE_MIG_ENABLE {
		return false, nil, nil
	}

	count, ret := device.GetMaxMigDeviceCount()
	if ret != nvml.SUCCESS {
		return false, nil, fmt.Errorf("Failed getting MIG device count for GPU at %q: %v", pciAddress, ret)
	}

	for i := range count {
		migDevice, ret := device.GetMigDeviceHandleByIndex(i)
		if ret == nvml.ERROR_NOT_FOUND || ret == nvml.ERROR_INVALID_ARGUMENT {
			continue
		}

		if ret != nvml.SUCCESS {
			return false, nil, fmt.Errorf("Failed getting MIG device handle at index %d on GPU at %q: %v", i, pciAddress, ret)
		}

		giID, ret := migDevice.GetGpuInstanceId()
		if ret != nvml.SUCCESS {
			return false, nil, fmt.Errorf("Failed getting GPU instance ID for MIG device %d on GPU at %q: %v", i, pciAddress, ret)
		}

		ciID, ret := migDevice.GetComputeInstanceId()
		if ret != nvml.SUCCESS {
			return false, nil, fmt.Errorf("Failed getting compute instance ID for MIG device %d on GPU at %q: %v", i, pciAddress, ret)
		}

		if match != nil && !match(giID, ciID) {
			continue
		}

		uuid, ret := migDevice.GetUUID()
		if ret != nvml.SUCCESS {
			return false, nil, fmt.Errorf("Failed getting UUID for MIG device %d on GPU at %q: %v", i, pciAddress, ret)
		}

		devices = append(devices, MIGDevice{
			UUID: uuid,
			GI:   giID,
			CI:   ciID,
		})

		if match != nil {
			break
		}
	}

	return true, devices, nil
}

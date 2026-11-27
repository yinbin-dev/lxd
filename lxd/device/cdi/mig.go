package cdi

// MIGDevice identifies one MIG device of a GPU.
type MIGDevice struct {
	// UUID is the NVML UUID of the MIG device.
	UUID string

	// GI is the GPU instance ID. It is unique only within the parent GPU.
	GI int

	// CI is the compute instance ID. It is unique only within the GPU instance.
	CI int
}

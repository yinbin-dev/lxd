package device

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/shared/api"
)

func TestGPUClaimServes(t *testing.T) {
	claim := gpuClaim{
		node: 1,
		free: map[string]bool{"0000:81:00.0": true, "0000:82:00.0": false},
	}

	tests := []struct {
		name string
		gpu  api.ResourcesGPUCard
		want bool
	}{
		{name: "Free GPU of the claimed row", gpu: api.ResourcesGPUCard{PCIAddress: "0000:81:00.0", Driver: "vfio-pci"}, want: true},
		{name: "GPU that a different instance holds", gpu: api.ResourcesGPUCard{PCIAddress: "0000:82:00.0"}},
		{name: "GPU of a different row", gpu: api.ResourcesGPUCard{PCIAddress: "0000:83:00.0"}},
		{name: "GPU with active VFs", gpu: api.ResourcesGPUCard{PCIAddress: "0000:81:00.0", SRIOV: &api.ResourcesGPUCardSRIOV{CurrentVFs: 2}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serves, err := claim.serves(tt.gpu)
			require.NoError(t, err)
			assert.Equal(t, tt.want, serves)
		})
	}
}

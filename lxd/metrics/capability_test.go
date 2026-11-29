package metrics

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCapabilitySamples(t *testing.T) {
	SetCapabilityGauge(DevicesWithoutNUMANode, map[string]string{"device_type": "gpu"}, 2)
	SetCapabilityGauge(DevicesWithoutNUMANode, map[string]string{"device_type": "gpu"}, 3)
	SetCapabilityGauge(DevicesWithoutNUMANode, map[string]string{"device_type": "nic"}, 0)

	samples := CapabilitySamples()[DevicesWithoutNUMANode]
	assert.Equal(t, []Sample{
		{Labels: map[string]string{"device_type": "gpu"}, Value: 3},
		{Labels: map[string]string{"device_type": "nic"}, Value: 0},
	}, samples)
}

func TestIncreaseCapabilityCounter(t *testing.T) {
	labels := map[string]string{"b": "2", "a": "1"}
	IncreaseCapabilityCounter(WarningsTotal, labels)
	IncreaseCapabilityCounter(WarningsTotal, map[string]string{"a": "1", "b": "2"})

	samples := CapabilitySamples()[WarningsTotal]
	assert.Equal(t, []Sample{{Labels: labels, Value: 2}}, samples)
}

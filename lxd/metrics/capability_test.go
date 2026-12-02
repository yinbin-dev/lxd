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

func TestDeleteCapabilityGauge(t *testing.T) {
	first := map[string]string{"project": "default", "name": "c1", "type": "container"}
	second := map[string]string{"project": "default", "name": "v1", "type": "virtual-machine"}
	SetCapabilityGauge(CapabilityApplyFailedCPUs, first, 4)
	SetCapabilityGauge(CapabilityApplyFailedCPUs, second, 2)

	DeleteCapabilityGauge(CapabilityApplyFailedCPUs, first)
	DeleteCapabilityGauge(CapabilityApplyFailedCPUs, map[string]string{"project": "default", "name": "missing"})

	samples := CapabilitySamples()[CapabilityApplyFailedCPUs]
	assert.Equal(t, []Sample{{Labels: second, Value: 2}}, samples)
}

func TestCapabilityApplyFailedCPUsIsGauge(t *testing.T) {
	m := NewMetricSet(nil)
	m.AddSamples(CapabilityApplyFailedCPUs, Sample{Labels: map[string]string{"project": "default", "name": "v1", "type": "virtual-machine"}, Value: 4})
	assert.Contains(t, m.String(), "# TYPE lxd_capability_apply_failed_cpus gauge")
}

func TestCapabilityMoveIncompleteIsGauge(t *testing.T) {
	m := NewMetricSet(nil)
	m.AddSamples(CapabilityMoveIncomplete, Sample{Labels: map[string]string{"project": "default", "name": "v1", "type": "virtual-machine"}, Value: 1})
	assert.Contains(t, m.String(), "# TYPE lxd_capability_move_incomplete gauge")
}

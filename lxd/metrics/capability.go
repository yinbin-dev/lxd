package metrics

import (
	"maps"
	"slices"
	"strings"
	"sync"
)

// capabilityStore holds the capability placement metrics that LXD keeps in process memory.
var capabilityStore = struct {
	mu      sync.Mutex
	samples map[MetricType]map[string]Sample
}{samples: map[MetricType]map[string]Sample{}}

// labelKey returns a key that is the same for two equal label sets.
func labelKey(labels map[string]string) string {
	var key strings.Builder
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		key.WriteString(name)
		key.WriteString("=")
		key.WriteString(labels[name])
		key.WriteString(",")
	}

	return key.String()
}

// SetCapabilityGauge sets the value of the sample of metric with labels.
func SetCapabilityGauge(metric MetricType, labels map[string]string, value float64) {
	capabilityStore.mu.Lock()
	defer capabilityStore.mu.Unlock()

	if capabilityStore.samples[metric] == nil {
		capabilityStore.samples[metric] = map[string]Sample{}
	}

	capabilityStore.samples[metric][labelKey(labels)] = Sample{Labels: maps.Clone(labels), Value: value}
}

// DeleteCapabilityGauge removes the sample of metric with labels.
func DeleteCapabilityGauge(metric MetricType, labels map[string]string) {
	capabilityStore.mu.Lock()
	defer capabilityStore.mu.Unlock()

	delete(capabilityStore.samples[metric], labelKey(labels))
}

// IncreaseCapabilityCounter adds one to the sample of metric with labels.
func IncreaseCapabilityCounter(metric MetricType, labels map[string]string) {
	capabilityStore.mu.Lock()
	defer capabilityStore.mu.Unlock()

	if capabilityStore.samples[metric] == nil {
		capabilityStore.samples[metric] = map[string]Sample{}
	}

	key := labelKey(labels)
	sample, ok := capabilityStore.samples[metric][key]
	if !ok {
		sample = Sample{Labels: maps.Clone(labels)}
	}

	sample.Value++
	capabilityStore.samples[metric][key] = sample
}

// CapabilitySamples returns a copy of the capability placement metrics that LXD keeps in process memory.
func CapabilitySamples() map[MetricType][]Sample {
	capabilityStore.mu.Lock()
	defer capabilityStore.mu.Unlock()

	out := make(map[MetricType][]Sample, len(capabilityStore.samples))
	for metric, samples := range capabilityStore.samples {
		for _, key := range slices.Sorted(maps.Keys(samples)) {
			sample := samples[key]
			out[metric] = append(out[metric], Sample{Labels: maps.Clone(sample.Labels), Value: sample.Value})
		}
	}

	return out
}

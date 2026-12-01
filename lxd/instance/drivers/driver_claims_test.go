package drivers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/shared/features"
)

func TestClaims(t *testing.T) {
	// A snapshot keeps no claim, and its claims do nothing.
	snapshot := &common{isSnapshot: true}
	assert.Equal(t, noCapabilityClaims{}, snapshot.claims())
	hook, err := snapshot.claims().claimAtStart(context.Background())
	require.NoError(t, err)
	hook()
	snapshot.claims().release()
	require.NoError(t, snapshot.claims().reconcileRunning(context.Background(), nil))

	// An instance keeps a claim only while the capability_placement preview is on.
	d := &common{}
	if features.IsEnabled(features.CapabilityPlacement) {
		assert.Equal(t, localCapabilityClaims{d: d}, d.claims())
	} else {
		assert.Equal(t, noCapabilityClaims{}, d.claims())
	}
}

func TestStartUnmetKeys(t *testing.T) {
	config := map[string]string{
		"limits.cpu":          "2",
		"volatile.gpu0.unmet": "true",
		"volatile.gpu1.unmet": "true",
	}

	assert.Equal(t, map[string]string{"limits.cpu": "2"}, withoutUnmetKeys(config))

	// gpu0 got a unit at this start, and gpu1 stays without one.
	changes := withStaleUnmetKeysCleared(config, map[string]string{"volatile.gpu1.unmet": "true"})
	assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "", "volatile.gpu1.unmet": "true"}, changes)

	// No change of the claim gives the removal of each stale key.
	assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "", "volatile.gpu1.unmet": ""}, withStaleUnmetKeysCleared(config, nil))
}

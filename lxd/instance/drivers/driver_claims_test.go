package drivers

import (
	"context"
	"testing"
	"time"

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
	snapshot.claims().hold(time.Now())
	require.NoError(t, snapshot.claims().reconcileRunning(context.Background(), nil))
	require.NoError(t, snapshot.claims().releaseDropped(context.Background(), nil))
	require.NoError(t, snapshot.claims().checkRunning(context.Background()))

	// An instance keeps a claim only while the capability_placement preview is on.
	d := &common{}
	if features.IsEnabled(features.CapabilityPlacement) {
		assert.Equal(t, localCapabilityClaims{d: d}, d.claims())
	} else {
		assert.Equal(t, noCapabilityClaims{}, d.claims())
	}
}

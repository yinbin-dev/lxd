package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/features"
)

func TestClaimSweeps(t *testing.T) {
	var ran []string
	sweep := func(label string, err error) claimSweep {
		return claimSweep{
			Label: label,
			Run: func(context.Context, *state.State, time.Time) error {
				ran = append(ran, label)
				return err
			},
		}
	}

	// The sweeps run in order, and a failed sweep does not stop the next one.
	runClaimSweeps(context.Background(), nil, []claimSweep{
		sweep("first", errors.New("Failed reading")),
		sweep("second", nil),
	})

	if features.IsEnabled(features.CapabilityPlacement) {
		assert.Equal(t, []string{"first", "second"}, ran)
	} else {
		assert.Empty(t, ran)
	}
}

package main

import (
	"context"
	"time"

	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/features"
	"github.com/canonical/lxd/shared/logger"
)

// claimSweep is one background job over the capability claims of this member.
type claimSweep struct {
	// Label names the job in the log.
	Label string

	// Run runs the job at now.
	Run func(ctx context.Context, s *state.State, now time.Time) error
}

// runClaimSweeps runs sweeps in order while the capability_placement preview is on, and logs the failure of each.
func runClaimSweeps(ctx context.Context, s *state.State, sweeps []claimSweep) {
	if !features.IsEnabled(features.CapabilityPlacement) {
		return
	}

	for _, sweep := range sweeps {
		err := sweep.Run(ctx, s, time.Now())
		if err != nil {
			logger.Warn("Failed running a claim sweep", logger.Ctx{"sweep": sweep.Label, "err": err})
		}
	}
}

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/operationlock"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/logger"
)

// claimHoldRunLimit is the most claim holds that one run of the expiry releases.
const claimHoldRunLimit = 100

// expireClaimHolds releases the claims of the stopped instances of this member whose claim hold expired at now, oldest
// hold first, at most claimHoldRunLimit in one run, and sets lxd_placement_claim_holds. The expiry does not operate
// while the member has its placement hold.
func expireClaimHolds(ctx context.Context, s *state.State, now time.Time) error {
	var placementHold bool
	var holds map[int64]time.Time
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
		if err != nil {
			return err
		}

		placementHold = member.PlacementHold
		holds, err = dbCluster.GetNodeClaimHolds(ctx, tx.Tx(), member.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("Failed reading the claim holds of this member: %w", err)
	}

	remaining := len(holds)
	if !placementHold {
		policy := placement.NewHoldPolicy(s.GlobalConfig.PlacementClaimExpiry())
		releases := 0
		for _, instanceID := range policy.Due(holds, now) {
			if releases == claimHoldRunLimit {
				break
			}

			released, err := expireClaimHold(ctx, s, instanceID, policy, now)
			if err != nil {
				logger.Warn("Failed releasing the claim of an expired claim hold", logger.Ctx{"instanceID": instanceID, "err": err})
				continue
			}

			if released {
				releases++
				remaining--
				metrics.IncreaseCapabilityCounter(metrics.PlacementClaimHoldExpiredTotal, nil)
			}
		}
	}

	metrics.SetCapabilityGauge(metrics.PlacementClaimHolds, nil, float64(remaining))
	return nil
}

// expireClaimHold releases the claim of the instance with instanceID on this member, and deletes its claim hold, when
// the hold expired at now for policy. It returns false when it releases nothing: the instance runs, an operation holds
// it, its move record is not finished, a move took it to a different member, or a start or a stop changed
// its hold.
func expireClaimHold(ctx context.Context, s *state.State, instanceID int64, policy placement.HoldPolicy, now time.Time) (bool, error) {
	inst, err := instance.LoadByID(s, int(instanceID))
	if err != nil {
		return false, err
	}

	// The expiry holds the instance like an update, so no start runs with the release.
	op, err := operationlock.Create(inst.Project().Name, inst.Name(), operationlock.ActionUpdate, false, false)
	if err != nil {
		return false, nil
	}

	defer op.Done(nil)

	if inst.IsRunning() {
		return false, nil
	}

	released := false
	err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		open, err := moveClaims.RecordOpen(ctx, tx, int(instanceID))
		if err != nil || open {
			return err // The move owns the claims of the instance until its record finishes.
		}

		released, err = instance.ClaimsOf(tx, tx.GetNodeID(), instanceID).Expire(ctx, policy, now)
		return err
	})
	if err != nil {
		return false, err
	}

	return released, nil
}

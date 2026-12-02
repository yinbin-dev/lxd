package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/operationlock"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/lxd/task"
	"github.com/canonical/lxd/shared/entity"
	"github.com/canonical/lxd/shared/logger"
)

// capabilityApplyRetries is the most retries for one failure of a live CPU change.
const capabilityApplyRetries = 5

// capabilityApplyRunLimit is the most applies in one run of the retry task.
const capabilityApplyRunLimit = 5

// capabilityApplyTimeout is the time limit of one apply.
const capabilityApplyTimeout = 30 * time.Second

// minutelyClaimSweeps are the jobs of the task that runs each minute.
var minutelyClaimSweeps = []claimSweep{
	{
		Label: "placement hold clear retry",
		Run:   retryPlacementHoldClear,
	},
	{
		Label: "capability apply retry",
		Run:   retryCapabilityApply,
	},
	{
		Label: "foreign move claims",
		Run:   releaseForeignMoveClaims,
	},
	{
		Label: "claim hold expiry",
		Run:   expireClaimHolds,
	},
}

// retryCapabilityApplyTask returns the task that clears, one time each minute, a placement hold whose clear failed,
// applies again the CPUs of the running guests with InstanceCapabilityApplyFailed on this member, releases the claims
// that moves left on this member, and releases the claims of the stopped instances of this member whose claim hold
// expired.
func retryCapabilityApplyTask(stateFunc func() *state.State) (task.Func, task.Schedule) {
	f := func(ctx context.Context) {
		runClaimSweeps(ctx, stateFunc(), minutelyClaimSweeps)
	}

	return f, task.Every(time.Minute, task.SkipFirst)
}

// retryCapabilityApply applies again the CPUs of each running guest with a due InstanceCapabilityApplyFailed on this
// member, oldest warning first, at most capabilityApplyRunLimit in one run. A guest that gets its CPUs releases the
// units that its config drops, and loses the warning and its gauge series. The task does not operate while the member
// has its placement hold.
func retryCapabilityApply(ctx context.Context, s *state.State, now time.Time) error {
	var held bool
	var warnings []dbCluster.Warning
	err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
		if err != nil {
			return err
		}

		held = member.PlacementHold
		typeCode := warningtype.InstanceCapabilityApplyFailed
		warnings, err = dbCluster.GetWarnings(ctx, tx.Tx(), dbCluster.WarningFilter{
			Node:     &member.Name,
			TypeCode: &typeCode,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("Failed reading the instances whose guests do not use their claimed CPUs: %w", err)
	}

	if held {
		return nil
	}

	applies := 0
	for _, warning := range oldestCapabilityApplies(warnings) {
		if applies == capabilityApplyRunLimit {
			return nil
		}

		if !capabilityApplyDue(warning, now) {
			continue
		}

		inst, err := instance.LoadByID(s, warning.EntityID)
		if err != nil {
			logger.Warn("Failed loading the instance of a CPU retry", logger.Ctx{"instanceID": warning.EntityID, "err": err})
			continue
		}

		// The task holds the instance like an update, so no start, stop, or update runs with the retry.
		op, err := operationlock.Create(inst.Project().Name, inst.Name(), operationlock.ActionUpdate, false, false)
		if err != nil {
			continue
		}

		// Load the instance again under the lock, for its current config.
		inst, err = instance.LoadByID(s, warning.EntityID)
		if err != nil {
			op.Done(err)
			continue
		}

		if !inst.IsRunning() {
			err := s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
				return instance.WarningsOf(inst).ClearApplyFailed(ctx, tx)
			})
			if err != nil {
				logger.Warn("Failed clearing the CPU warning of a stopped instance", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
			}

			op.Done(nil)
			continue
		}

		applies++
		retryCapabilityApplyInstance(ctx, s, inst, op)
	}

	return nil
}

// liveCPUInstance is an instance driver that can apply the CPUs of its config and of its claim to its running guest.
type liveCPUInstance interface {
	ApplyLiveCPUs() error
}

// retryCapabilityApplyInstance applies the CPUs of the expanded config of inst to its running guest, under the
// operation op that holds the instance. When the guest then uses them, it reconciles the claims of the instance.
// Otherwise it records the failure again. It ends op, or leaves that to an apply that did not return in time.
func retryCapabilityApplyInstance(ctx context.Context, s *state.State, inst instance.Instance, op *operationlock.InstanceOperation) {
	release := func() { op.Done(nil) }

	requirement, err := placement.DeriveCapabilityRequirement(inst.Type(), inst.ExpandedConfig(), inst.ExpandedDevices())
	if err != nil {
		logger.Warn("Failed deriving the capability requirement", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
		release()
		return
	}

	live, ok := inst.(liveCPUInstance)
	if !ok {
		release()
		return
	}

	// liveKnown tells if liveCPUs is the CPU count that the guest uses.
	liveCPUs, agree, applyErr := guestCPUsAgree(inst, *requirement)
	liveKnown := applyErr == nil
	timedOut := false
	if applyErr == nil && !agree {
		timedOut, applyErr = applyLiveCPUsWithTimeout(live, capabilityApplyTimeout, release)
		if applyErr == nil {
			liveCPUs, agree, applyErr = guestCPUsAgree(inst, *requirement)
			liveKnown = applyErr == nil
		}

		if applyErr == nil && !agree {
			applyErr = errors.New("The guest does not use the CPUs of its config")
		}
	}

	reconciled := false
	err = s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		if applyErr == nil {
			reconciled = true
			return reconcileRunningLocalInstance(ctx, tx, inst)
		}

		// Without the CPU count of the guest, the gauge keeps its value, and the attempt counts.
		if !liveKnown {
			return tx.UpsertWarningLocalNode(ctx, inst.Project().Name, entity.TypeInstance, inst.ID(), warningtype.InstanceCapabilityApplyFailed, applyErr.Error())
		}

		claim, claimErr := dbCluster.GetInstanceClaim(ctx, tx.Tx(), tx.GetNodeID(), int64(inst.ID()))
		if claimErr != nil {
			return claimErr
		}

		return instance.WarningsOf(inst).RecordApplyFailed(ctx, tx, placement.CPUsOf(claim)-liveCPUs, applyErr.Error())
	})
	if err != nil {
		logger.Warn("Failed recording the CPU retry of an instance", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
	}

	// A guest that does not hold its CPU count gets the CPUs of its new claim after the reconcile.
	_, counts := inst.(liveCPUCounter)
	if err == nil && reconciled && !counts {
		err = live.ApplyLiveCPUs()
		if err != nil {
			logger.Warn("Failed applying the CPUs of the claim", logger.Ctx{"project": inst.Project().Name, "instance": inst.Name(), "err": err})
		}
	}

	if !timedOut {
		release()
	}
}

// capabilityApplyDue reports whether the next retry of warning is due at now. The count of the warning is the number
// of attempts. The retry after attempt n waits 2^(n-1) minutes after the last attempt, and no retry follows attempt
// capabilityApplyRetries+1.
func capabilityApplyDue(warning dbCluster.Warning, now time.Time) bool {
	if warning.Count > capabilityApplyRetries || warning.Count < 1 {
		return false
	}

	wait := time.Minute << (warning.Count - 1)
	return !now.Before(warning.LastSeenDate.Add(wait))
}

// oldestCapabilityApplies returns warnings in the order of their first failure, oldest first.
func oldestCapabilityApplies(warnings []dbCluster.Warning) []dbCluster.Warning {
	sorted := slices.Clone(warnings)
	slices.SortStableFunc(sorted, func(a dbCluster.Warning, b dbCluster.Warning) int {
		return a.FirstSeenDate.Compare(b.FirstSeenDate)
	})

	return sorted
}

// applyLiveCPUsWithTimeout runs ApplyLiveCPUs of live, and returns true and an error when it does not return in
// timeout. An apply that did not return in time runs release when it returns. No transaction is open during the
// apply.
func applyLiveCPUsWithTimeout(live liveCPUInstance, timeout time.Duration, release func()) (bool, error) {
	done := make(chan error, 1)
	go func() {
		done <- live.ApplyLiveCPUs()
	}()

	select {
	case err := <-done:
		return false, err
	case <-time.After(timeout):
		go func() {
			lateErr := <-done
			if lateErr != nil {
				logger.Warn("The CPU apply that did not return in time failed", logger.Ctx{"err": lateErr})
			}

			release()
		}()

		return true, errors.New("Timed out applying the CPUs of the guest")
	}
}

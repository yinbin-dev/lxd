package drivers

import (
	"context"
	"errors"
	"time"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/operationlock"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/features"
	"github.com/canonical/lxd/shared/logger"
	"github.com/canonical/lxd/shared/revert"
)

// capabilityClaims keeps the capability claim of an instance on this member in step with its config and its run state.
type capabilityClaims interface {
	// claimAtStart makes the claim agree with the expanded config before the devices start, and returns the hook that
	// holds the claim again.
	claimAtStart(ctx context.Context) (revert.Hook, error)

	// hold keeps the claim of the stopped instance with a claim hold that started at heldSince.
	hold(heldSince time.Time)

	// reconcileRunning makes the claim of the running instance agree with its expanded config in tx.
	reconcileRunning(ctx context.Context, tx *db.ClusterTx) error

	// checkRunning returns the error that reconcileRunning returns for the expanded config of the running instance,
	// and changes nothing.
	checkRunning(ctx context.Context) error

	// releaseDropped releases in tx the units that the expanded config of the stopped instance drops.
	releaseDropped(ctx context.Context, tx *db.ClusterTx) error
}

// claims returns the capability claims of the instance. A snapshot keeps no claim, and no instance keeps one while the
// capability_placement preview is off.
func (d *common) claims() capabilityClaims {
	if !features.IsEnabled(features.CapabilityPlacement) || d.IsSnapshot() {
		return noCapabilityClaims{}
	}

	return localCapabilityClaims{d: d}
}

// capabilityWarnings returns the capability warnings of the instance.
func (d *common) capabilityWarnings() instance.CapabilityWarnings {
	return instance.CapabilityWarnings{
		Project: d.project.Name,
		Name:    d.name,
		Type:    d.dbType,
		ID:      d.id,
	}
}

// noCapabilityClaims is the capabilityClaims of an instance that keeps no capability claim.
type noCapabilityClaims struct{}

// claimAtStart returns a hook that does nothing.
func (noCapabilityClaims) claimAtStart(context.Context) (revert.Hook, error) {
	return func() {}, nil
}

// hold does nothing.
func (noCapabilityClaims) hold(time.Time) {}

// reconcileRunning does nothing.
func (noCapabilityClaims) reconcileRunning(context.Context, *db.ClusterTx) error {
	return nil
}

// releaseDropped does nothing.
func (noCapabilityClaims) releaseDropped(context.Context, *db.ClusterTx) error {
	return nil
}

// checkRunning does nothing.
func (noCapabilityClaims) checkRunning(context.Context) error {
	return nil
}

// localCapabilityClaims is the capabilityClaims of an instance that keeps a capability claim on this member.
type localCapabilityClaims struct {
	d *common
}

// of returns the claims of the instance on this member in tx.
func (c localCapabilityClaims) of(tx *db.ClusterTx) instance.InstanceClaims {
	return instance.ClaimsOf(tx, tx.GetNodeID(), int64(c.d.id))
}

// reconcile makes the claim of the instance agree with its expanded config for intent, in tx, writes the changes to
// its volatile.<name>.unmet keys, and returns them.
func (c localCapabilityClaims) reconcile(ctx context.Context, tx *db.ClusterTx, intent placement.Intent) (map[string]string, error) {
	return c.of(tx).Reconcile(ctx, instance.ClaimSubject{
		Type:            c.d.dbType,
		ExpandedConfig:  c.d.expandedConfig,
		ExpandedDevices: c.d.expandedDevices,
		LocalConfig:     c.d.localConfig,
	}, intent)
}

// claimAtStart makes the capability claim of the instance agree with its expanded config before its devices start,
// records the volatile.<name>.unmet keys of the claim, and ends the claim hold of the instance. The returned hook holds
// the claim again, with the hold that the instance had before the start, or with a new hold.
func (c localCapabilityClaims) claimAtStart(ctx context.Context) (revert.Hook, error) {
	var changes map[string]string
	var heldSince time.Time
	var held bool
	err := c.d.state.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		heldSince, held, err = c.of(tx).HeldSince(ctx)
		if err != nil {
			return err
		}

		changes, err = c.reconcile(ctx, tx, placement.IntentStart)
		if err != nil {
			return err
		}

		// The instance runs with its claim, so the claim has no hold.
		err = c.of(tx).EndHold(ctx)
		if err != nil {
			return err
		}

		// The start applies the CPUs of the config to the guest.
		return c.d.capabilityWarnings().Clear(ctx, tx)
	})
	if err != nil {
		return nil, err
	}

	applyUnmetChanges(c.d.localConfig, changes)
	applyUnmetChanges(c.d.expandedConfig, changes)

	return func() {
		if !held {
			heldSince = time.Now()
		}

		c.hold(heldSince)
	}, nil
}

// release releases the capability claim of the instance on this member, and deletes its claim hold. A failure leaves
// the claim, which the next start, the hold expiry, or the startup reconciliation of the member corrects.
func (c localCapabilityClaims) release() {
	err := c.d.state.DB.Cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		err := c.of(tx).Release(ctx)
		if err != nil {
			return err
		}

		return c.d.capabilityWarnings().Clear(ctx, tx)
	})
	if err != nil {
		c.d.logger.Warn("Failed releasing the capability claim", logger.Ctx{"err": err})
	}
}

// holdPolicy returns the claim hold policy of instances.placement.claim.expiry.
func (c localCapabilityClaims) holdPolicy() placement.HoldPolicy {
	if c.d.state.GlobalConfig == nil {
		return placement.NewHoldPolicy("")
	}

	return placement.NewHoldPolicy(c.d.state.GlobalConfig.PlacementClaimExpiry())
}

// hold keeps the capability claim of the stopped instance on this member, with a claim hold that started at
// heldSince. It releases the claim when instances.placement.claim.expiry turns the hold off. A failure leaves the
// claim, which the next start, the hold expiry, or the startup reconciliation of the member corrects.
func (c localCapabilityClaims) hold(heldSince time.Time) {
	if !c.holdPolicy().On() {
		c.release()
		return
	}

	err := c.d.state.DB.Cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		err := c.of(tx).Hold(ctx, heldSince)
		if err != nil {
			return err
		}

		return c.d.capabilityWarnings().Clear(ctx, tx)
	})
	if err != nil {
		c.d.logger.Warn("Failed holding the capability claim", logger.Ctx{"err": err})
	}
}

// releaseDropped releases, in tx, the units of the held claim of the stopped instance that its new expanded config
// drops, and applies the changes to the volatile.<name>.unmet keys to the local config. A stopped instance without a
// claim hold has no claim to change. The next start claims the units that the config adds.
func (c localCapabilityClaims) releaseDropped(ctx context.Context, tx *db.ClusterTx) error {
	_, held, err := c.of(tx).HeldSince(ctx)
	if err != nil || !held {
		return err
	}

	changes, err := c.reconcile(ctx, tx, placement.IntentStoppedUpdate)
	if err != nil {
		return err
	}

	applyUnmetChanges(c.d.localConfig, changes)

	return nil
}

// reconcileRunning makes the capability claims of a running instance agree with its expanded config, in tx, and
// applies the changes to the volatile.<name>.unmet keys to the local config. The live change of the guest is complete
// at this point, so it also clears the capability warnings of the instance.
func (c localCapabilityClaims) reconcileRunning(ctx context.Context, tx *db.ClusterTx) error {
	changes, err := c.reconcile(ctx, tx, placement.IntentRunningUpdate)
	if err != nil {
		return err
	}

	err = c.d.capabilityWarnings().Clear(ctx, tx)
	if err != nil {
		return err
	}

	applyUnmetChanges(c.d.localConfig, changes)

	return nil
}

// errClaimCheck rolls back the transaction of checkRunning.
var errClaimCheck = errors.New("Claim check")

// checkRunning returns the error that reconcileRunning returns for the expanded config of the running instance. It
// rolls back its transaction, so it changes nothing.
func (c localCapabilityClaims) checkRunning(ctx context.Context) error {
	err := c.d.state.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := c.reconcile(ctx, tx, placement.IntentRunningUpdate)
		if err != nil {
			return err
		}

		return errClaimCheck
	})
	if errors.Is(err, errClaimCheck) {
		return nil
	}

	return err
}

// applyUnmetChanges applies changes to the volatile.<name>.unmet keys to config: an empty value removes the key.
func applyUnmetChanges(config map[string]string, changes map[string]string) {
	for key, value := range changes {
		if value == "" {
			delete(config, key)
		} else {
			config[key] = value
		}
	}
}

// reconcileClaimsAtUpdate makes the capability claims of the instance follow its new expanded config in tx. A running
// instance reconciles its claims, and a stopped instance with a claim hold releases the units that the config drops.
func (d *common) reconcileClaimsAtUpdate(ctx context.Context, tx *db.ClusterTx, isRunning bool) error {
	if isRunning {
		return d.claims().reconcileRunning(ctx, tx)
	}

	return d.claims().releaseDropped(ctx, tx)
}

// holdCapabilityClaimsIfStopped holds the capability claim of inst when it does not run. A restart or a restore keeps
// the claim over its stop, so a failure before the start leaves a stopped instance with a claim.
func (d *common) holdCapabilityClaimsIfStopped(inst instance.Instance) {
	if inst.IsRunning() {
		return
	}

	d.claims().hold(time.Now())
}

// holdCapabilityClaimsAtStop holds the capability claim of the instance after its devices stop. A reboot, a restart,
// and a restore start the instance again, so these stops keep the claim without a hold. A host shutdown keeps the claim
// until the autostart, and the startup reconciliation of the member holds the claim of each instance that does not
// start again.
func (d *common) holdCapabilityClaimsAtStop(op *operationlock.InstanceOperation, target string) {
	if target == "reboot" || op.ActionMatch(operationlock.ActionRestart, operationlock.ActionRestore) {
		return
	}

	if d.state.ShutdownCtx != nil && d.state.ShutdownCtx.Err() != nil {
		return
	}

	d.claims().hold(time.Now())
}

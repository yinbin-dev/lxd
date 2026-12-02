package drivers

import (
	"context"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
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
	// releases the claim.
	claimAtStart(ctx context.Context) (revert.Hook, error)

	// release releases the claim of the stopped instance.
	release()

	// reconcileRunning makes the claim of the running instance agree with its expanded config in tx.
	reconcileRunning(ctx context.Context, tx *db.ClusterTx) error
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

// release does nothing.
func (noCapabilityClaims) release() {}

// reconcileRunning does nothing.
func (noCapabilityClaims) reconcileRunning(context.Context, *db.ClusterTx) error {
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

// reconcile makes the capability claims of the instance agree with its expanded config, in tx, writes the changes to
// its volatile.<name>.unmet keys, and returns them. running tells if the instance runs.
func (c localCapabilityClaims) reconcile(ctx context.Context, tx *db.ClusterTx, running bool) (map[string]string, error) {
	intent := placement.IntentStart
	if running {
		intent = placement.IntentRunningUpdate
	}

	return c.of(tx).Reconcile(ctx, instance.ClaimSubject{
		Type:            c.d.dbType,
		ExpandedConfig:  c.d.expandedConfig,
		ExpandedDevices: c.d.expandedDevices,
		LocalConfig:     c.d.localConfig,
	}, intent)
}

// claimAtStart makes the capability claim of the instance agree with its expanded config before its devices start,
// and records the volatile.<name>.unmet keys of the claim. The returned hook releases the claim on this member.
func (c localCapabilityClaims) claimAtStart(ctx context.Context) (revert.Hook, error) {
	var changes map[string]string
	err := c.d.state.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		changes, err = c.reconcile(ctx, tx, false)
		if err != nil {
			return err
		}

		// The start applies the CPUs of the config to the guest.
		return c.d.capabilityWarnings().Clear(ctx, tx)
	})
	if err != nil {
		return nil, err
	}

	for key, value := range changes {
		if value == "" {
			delete(c.d.localConfig, key)
			delete(c.d.expandedConfig, key)
		} else {
			c.d.localConfig[key] = value
			c.d.expandedConfig[key] = value
		}
	}

	return c.release, nil
}

// release releases the capability claim of the instance on this member. A failure leaves the claim, which the next
// start or the startup reconciliation of the member corrects.
func (c localCapabilityClaims) release() {
	err := c.d.state.DB.Cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		err := dbCluster.ReleaseInstanceClaimsOnNode(ctx, tx.Tx(), int64(c.d.id), tx.GetNodeID())
		if err != nil {
			return err
		}

		return c.d.capabilityWarnings().Clear(ctx, tx)
	})
	if err != nil {
		c.d.logger.Warn("Failed releasing the capability claim", logger.Ctx{"err": err})
	}
}

// reconcileRunning makes the capability claims of a running instance agree with its expanded config, in tx, and
// applies the changes to the volatile.<name>.unmet keys to the local config. The live change of the guest is complete
// at this point, so it also clears the capability warnings of the instance.
func (c localCapabilityClaims) reconcileRunning(ctx context.Context, tx *db.ClusterTx) error {
	changes, err := c.reconcile(ctx, tx, true)
	if err != nil {
		return err
	}

	err = c.d.capabilityWarnings().Clear(ctx, tx)
	if err != nil {
		return err
	}

	for key, value := range changes {
		if value == "" {
			delete(c.d.localConfig, key)
		} else {
			c.d.localConfig[key] = value
		}
	}

	return nil
}

// releaseCapabilityClaimsIfStopped releases the capability claim of inst when it does not run. A restart or a restore
// keeps the claim over its stop, so a failure before the start leaves a stopped instance with a claim.
func (d *common) releaseCapabilityClaimsIfStopped(inst instance.Instance) {
	if inst.IsRunning() {
		return
	}

	d.claims().release()
}

// releaseCapabilityClaimsAtStop releases the capability claim of the instance after its devices stop. A reboot, a
// restart, and a restore start the instance again, and a host shutdown keeps the claims until the autostart. Thus,
// these stops keep the claim.
func (d *common) releaseCapabilityClaimsAtStop(op *operationlock.InstanceOperation, target string) {
	if target == "reboot" || op.ActionMatch(operationlock.ActionRestart, operationlock.ActionRestore) {
		return
	}

	if d.state.ShutdownCtx != nil && d.state.ShutdownCtx.Err() != nil {
		return
	}

	d.claims().release()
}

package drivers

import (
	"context"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/features"
)

// capabilityClaims keeps the capability claim of an instance on this member in step with its config and its run state.
type capabilityClaims interface {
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

// noCapabilityClaims is the capabilityClaims of an instance that keeps no capability claim.
type noCapabilityClaims struct{}

// reconcileRunning does nothing.
func (noCapabilityClaims) reconcileRunning(context.Context, *db.ClusterTx) error {
	return nil
}

// localCapabilityClaims is the capabilityClaims of an instance that keeps a capability claim on this member.
type localCapabilityClaims struct {
	d *common
}

// reconcile makes the capability claims of the instance agree with its expanded config, in tx, and returns the changes
// to its volatile.<name>.unmet keys. running tells if the instance runs.
func (c localCapabilityClaims) reconcile(ctx context.Context, tx *db.ClusterTx, running bool) (map[string]string, error) {
	requirement, err := placement.DeriveCapabilityRequirement(c.d.dbType, c.d.expandedConfig, c.d.expandedDevices)
	if err != nil {
		return nil, err
	}

	member, err := tx.GetNodeByID(ctx, tx.GetNodeID())
	if err != nil {
		return nil, err
	}

	return placement.ReconcileClaims(ctx, tx, placement.ReconcileTarget{
		Member:      member,
		InstanceID:  int64(c.d.id),
		Requirement: requirement,
		LocalConfig: c.d.localConfig,
		RunningVM:   running && c.d.dbType == instancetype.VM,
		Running:     running,
	})
}

// reconcileRunning makes the capability claims of a running instance agree with its expanded config, in tx, and
// applies the changes to the volatile.<name>.unmet keys to the local config.
func (c localCapabilityClaims) reconcileRunning(ctx context.Context, tx *db.ClusterTx) error {
	changes, err := c.reconcile(ctx, tx, true)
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

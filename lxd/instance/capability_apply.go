package instance

import (
	"context"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/shared/entity"
)

// CapabilityWarnings are the capability warnings and the lxd_capability_apply_failed_cpus series of one instance.
type CapabilityWarnings struct {
	// Project is the project of the instance.
	Project string

	// Name is the name of the instance.
	Name string

	// Type is the type of the instance.
	Type instancetype.Type

	// ID is the ID of the instance row.
	ID int
}

// WarningsOf returns the capability warnings of inst.
func WarningsOf(inst Instance) CapabilityWarnings {
	return CapabilityWarnings{
		Project: inst.Project().Name,
		Name:    inst.Name(),
		Type:    inst.Type(),
		ID:      inst.ID(),
	}
}

// applyLabels returns the labels of the lxd_capability_apply_failed_cpus series of the instance.
func (w CapabilityWarnings) applyLabels() map[string]string {
	return map[string]string{
		"project": w.Project,
		"name":    w.Name,
		"type":    w.Type.String(),
	}
}

// RecordApplyFailed records InstanceCapabilityApplyFailed with message for the instance on the local member, and sets
// lxd_capability_apply_failed_cpus of the instance to unused, the CPUs of its claim that its guest does not use. Each
// record adds one to the count of the warning.
func (w CapabilityWarnings) RecordApplyFailed(ctx context.Context, tx *db.ClusterTx, unused int64, message string) error {
	err := tx.UpsertWarningLocalNode(ctx, w.Project, entity.TypeInstance, w.ID, warningtype.InstanceCapabilityApplyFailed, message)
	if err != nil {
		return err
	}

	metrics.SetCapabilityGauge(metrics.CapabilityApplyFailedCPUs, w.applyLabels(), float64(max(unused, 0)))
	return nil
}

// EnsureApplyFailed records InstanceCapabilityApplyFailed with message for the instance on the local member when the
// instance has no unresolved one, and keeps the count of an unresolved warning. A new record starts with a count of 1.
// It sets lxd_capability_apply_failed_cpus of the instance to unused.
func (w CapabilityWarnings) EnsureApplyFailed(ctx context.Context, tx *db.ClusterTx, unused int64, message string) error {
	localName, err := tx.GetLocalNodeName(ctx)
	if err != nil {
		return err
	}

	warnings, err := w.applyWarnings(ctx, tx, localName)
	if err != nil {
		return err
	}

	for _, warning := range warnings {
		if warning.Status != warningtype.StatusResolved {
			metrics.SetCapabilityGauge(metrics.CapabilityApplyFailedCPUs, w.applyLabels(), float64(max(unused, 0)))
			return nil
		}
	}

	err = w.ClearApplyFailedOnNode(ctx, tx, localName)
	if err != nil {
		return err
	}

	return w.RecordApplyFailed(ctx, tx, unused, message)
}

// ClearApplyFailed deletes InstanceCapabilityApplyFailed of the instance on the local member, and removes its series
// of lxd_capability_apply_failed_cpus. A later failure then starts with a count of 1.
func (w CapabilityWarnings) ClearApplyFailed(ctx context.Context, tx *db.ClusterTx) error {
	localName, err := tx.GetLocalNodeName(ctx)
	if err != nil {
		return err
	}

	return w.ClearApplyFailedOnNode(ctx, tx, localName)
}

// ClearApplyFailedOnNode deletes InstanceCapabilityApplyFailed of the instance on member nodeName, and removes the
// series of lxd_capability_apply_failed_cpus of the instance that this member keeps.
func (w CapabilityWarnings) ClearApplyFailedOnNode(ctx context.Context, tx *db.ClusterTx, nodeName string) error {
	warnings, err := w.applyWarnings(ctx, tx, nodeName)
	if err != nil {
		return err
	}

	for _, warning := range warnings {
		err := dbCluster.DeleteWarning(ctx, tx.Tx(), warning.UUID)
		if err != nil {
			return err
		}
	}

	metrics.DeleteCapabilityGauge(metrics.CapabilityApplyFailedCPUs, w.applyLabels())
	return nil
}

// resolveClaimFailed resolves InstanceCapabilityClaimFailed of the instance on the local member. The claims of the
// instance agree with its config again at this point.
func (w CapabilityWarnings) resolveClaimFailed(ctx context.Context, tx *db.ClusterTx) error {
	return w.resolve(ctx, tx, warningtype.InstanceCapabilityClaimFailed)
}

// resolve resolves the warnings of type typeCode of the instance on the local member.
func (w CapabilityWarnings) resolve(ctx context.Context, tx *db.ClusterTx, typeCode warningtype.Type) error {
	localName, err := tx.GetLocalNodeName(ctx)
	if err != nil {
		return err
	}

	warnings, err := w.warnings(ctx, tx, typeCode, localName)
	if err != nil {
		return err
	}

	for _, warning := range warnings {
		if warning.Status == warningtype.StatusResolved {
			continue
		}

		err := tx.UpdateWarningStatus(warning.UUID, warningtype.StatusResolved)
		if err != nil {
			return err
		}
	}

	return nil
}

// EnsureMoveIncomplete records InstanceMoveIncomplete with message for the instance on the local member when the
// instance has no unresolved one. The guest of the instance runs on this member, and its row names a different member.
func (w CapabilityWarnings) EnsureMoveIncomplete(ctx context.Context, tx *db.ClusterTx, message string) error {
	localName, err := tx.GetLocalNodeName(ctx)
	if err != nil {
		return err
	}

	warnings, err := w.warnings(ctx, tx, warningtype.InstanceMoveIncomplete, localName)
	if err != nil {
		return err
	}

	for _, warning := range warnings {
		if warning.Status != warningtype.StatusResolved {
			return nil
		}
	}

	return tx.UpsertWarningLocalNode(ctx, w.Project, entity.TypeInstance, w.ID, warningtype.InstanceMoveIncomplete, message)
}

// ResolveMoveIncomplete resolves InstanceMoveIncomplete of the instance on the local member. No guest of the instance
// runs on this member at this point.
func (w CapabilityWarnings) ResolveMoveIncomplete(ctx context.Context, tx *db.ClusterTx) error {
	return w.resolve(ctx, tx, warningtype.InstanceMoveIncomplete)
}

// Clear deletes InstanceCapabilityApplyFailed of the instance with its gauge series, and resolves
// InstanceCapabilityClaimFailed of the instance, on the local member. The claims and the guest of the instance agree
// with its config at this point.
func (w CapabilityWarnings) Clear(ctx context.Context, tx *db.ClusterTx) error {
	err := w.ClearApplyFailed(ctx, tx)
	if err != nil {
		return err
	}

	return w.resolveClaimFailed(ctx, tx)
}

// applyWarnings returns the InstanceCapabilityApplyFailed warnings of the instance on member nodeName.
func (w CapabilityWarnings) applyWarnings(ctx context.Context, tx *db.ClusterTx, nodeName string) ([]dbCluster.Warning, error) {
	return w.warnings(ctx, tx, warningtype.InstanceCapabilityApplyFailed, nodeName)
}

// warnings returns the warnings of type typeCode of the instance on member nodeName.
func (w CapabilityWarnings) warnings(ctx context.Context, tx *db.ClusterTx, typeCode warningtype.Type, nodeName string) ([]dbCluster.Warning, error) {
	entityType := dbCluster.EntityType(entity.TypeInstance)
	return dbCluster.GetWarnings(ctx, tx.Tx(), dbCluster.WarningFilter{
		Node:       &nodeName,
		TypeCode:   &typeCode,
		Project:    &w.Project,
		EntityType: &entityType,
		EntityID:   &w.ID,
	})
}

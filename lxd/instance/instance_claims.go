package instance

import (
	"context"
	"net/http"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

// InstanceClaims is the capability claim of one instance on one member, in one transaction.
type InstanceClaims struct {
	tx         *db.ClusterTx
	memberID   int64
	member     *db.NodeInfo // The row of the member, or nil when Reconcile reads it from tx.
	instanceID int64
}

// ClaimsOf returns the claims of instance instanceID on member memberID in tx.
func ClaimsOf(tx *db.ClusterTx, memberID int64, instanceID int64) InstanceClaims {
	return InstanceClaims{
		tx:         tx,
		memberID:   memberID,
		instanceID: instanceID,
	}
}

// ClaimsOn returns the claims of instance instanceID on member in tx, for a caller that has the row of the member.
func ClaimsOn(tx *db.ClusterTx, member db.NodeInfo, instanceID int64) InstanceClaims {
	return InstanceClaims{
		tx:         tx,
		memberID:   member.ID,
		member:     &member,
		instanceID: instanceID,
	}
}

// Reconcile makes the claim agree with the expanded config of subject for intent. When intent writes them, it writes
// the changes to the volatile.<name>.unmet keys of the instance, and returns them: "true" to set a key, and "" to
// remove it. The error has the HTTP status of the failure. Reconcile does nothing while the capability_placement
// preview is off.
func (c InstanceClaims) Reconcile(ctx context.Context, subject ClaimSubject, intent placement.Intent) (map[string]string, error) {
	if !features.IsEnabled(features.CapabilityPlacement) {
		return nil, nil
	}

	requirement, err := placement.DeriveCapabilityRequirement(subject.Type, subject.ExpandedConfig, subject.ExpandedDevices)
	if err != nil {
		return nil, api.StatusErrorf(http.StatusBadRequest, "Invalid capability requirement: %w", err)
	}

	member, err := c.memberRow(ctx)
	if err != nil {
		return nil, err
	}

	localConfig := subject.LocalConfig
	if intent.DecidesAgain() {
		localConfig = withoutUnmetKeys(subject.LocalConfig)
	}

	changes, err := placement.ReconcileClaims(ctx, c.tx, placement.ReconcileTarget{
		Member:      member,
		InstanceID:  c.instanceID,
		Type:        subject.Type,
		Requirement: requirement,
		LocalConfig: localConfig,
		Intent:      intent,
	})
	if err != nil {
		return nil, claimError(err)
	}

	if !intent.WritesUnmet() {
		return nil, nil
	}

	if intent.DecidesAgain() {
		changes = withStaleUnmetKeysCleared(subject.LocalConfig, changes)
	}

	if len(changes) == 0 {
		return changes, nil
	}

	err = c.tx.UpdateInstanceConfig(int(c.instanceID), changes)
	if err != nil {
		return nil, err
	}

	return changes, nil
}

// memberRow returns the row of the member: the row that ClaimsOn received, or the row in tx.
func (c InstanceClaims) memberRow(ctx context.Context) (db.NodeInfo, error) {
	if c.member != nil {
		return *c.member, nil
	}

	return c.tx.GetNodeByID(ctx, c.memberID)
}

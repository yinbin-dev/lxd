package instance

import (
	"context"
	"net/http"
	"time"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

// InstanceClaims is the capability claim of one instance on one member, with the claim hold of the instance, in one
// transaction.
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

// HeldSince returns the time at which the claim hold of the instance started, and false when the instance has no
// claim hold.
func (c InstanceClaims) HeldSince(ctx context.Context) (time.Time, bool, error) {
	return dbCluster.GetInstanceClaimHold(ctx, c.tx.Tx(), c.instanceID)
}

// Hold keeps the claim of the stopped instance with a claim hold that starts at since. An instance without a claim on
// the member has no claim hold.
func (c InstanceClaims) Hold(ctx context.Context, since time.Time) error {
	claimed, err := c.claimed(ctx)
	if err != nil {
		return err
	}

	if !claimed {
		return c.EndHold(ctx)
	}

	return dbCluster.SetInstanceClaimHold(ctx, c.tx.Tx(), c.instanceID, since)
}

// HoldIfMissing keeps the claim of the stopped instance with its claim hold, or with a claim hold that starts at now
// when it has none. An instance without a claim on the member has no claim hold.
func (c InstanceClaims) HoldIfMissing(ctx context.Context, now time.Time) error {
	claimed, err := c.claimed(ctx)
	if err != nil {
		return err
	}

	if !claimed {
		return c.EndHold(ctx)
	}

	_, held, err := c.HeldSince(ctx)
	if err != nil || held {
		return err
	}

	return dbCluster.SetInstanceClaimHold(ctx, c.tx.Tx(), c.instanceID, now)
}

// EndHold deletes the claim hold of the instance. The instance keeps its claim.
func (c InstanceClaims) EndHold(ctx context.Context) error {
	return dbCluster.DeleteInstanceClaimHold(ctx, c.tx.Tx(), c.instanceID)
}

// Release releases the claim of the instance on the member, and deletes the claim hold of the instance.
func (c InstanceClaims) Release(ctx context.Context) error {
	err := dbCluster.ReleaseInstanceClaimsOnNode(ctx, c.tx.Tx(), c.instanceID, c.memberID)
	if err != nil {
		return err
	}

	return c.EndHold(ctx)
}

// Expire releases the claim of the instance on the member, and deletes its claim hold, when the hold expired at now
// for policy. It returns false when it releases nothing: the instance row names a different member, the instance has
// no claim hold, or its hold did not expire.
func (c InstanceClaims) Expire(ctx context.Context, policy placement.HoldPolicy, now time.Time) (bool, error) {
	heldSince, held, err := dbCluster.GetInstanceClaimHoldOnNode(ctx, c.tx.Tx(), c.instanceID, c.memberID)
	if err != nil || !held {
		return false, err
	}

	if !policy.Expired(heldSince, now) {
		return false, nil
	}

	err = c.Release(ctx)
	if err != nil {
		return false, err
	}

	return true, nil
}

// memberRow returns the row of the member: the row that ClaimsOn received, or the row in tx.
func (c InstanceClaims) memberRow(ctx context.Context) (db.NodeInfo, error) {
	if c.member != nil {
		return *c.member, nil
	}

	return c.tx.GetNodeByID(ctx, c.memberID)
}

// claimed reports whether the instance holds a claim on the member.
func (c InstanceClaims) claimed(ctx context.Context) (bool, error) {
	claim, err := dbCluster.GetInstanceClaim(ctx, c.tx.Tx(), c.memberID, c.instanceID)
	if err != nil {
		return false, err
	}

	return !claim.IsEmpty(), nil
}

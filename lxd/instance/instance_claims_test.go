package instance

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

func TestInstanceClaimsReconcile(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	subject := func(required string, localConfig map[string]string) ClaimSubject {
		return ClaimSubject{
			Type:            instancetype.Container,
			ExpandedDevices: deviceConfig.Devices{"gpu0": {"type": "gpu", "required": required}},
			LocalConfig:     localConfig,
		}
	}

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedGPUMember(t, ctx, tx)
		config := func(id int) map[string]string {
			values, err := dbCluster.GetInstanceConfig(ctx, tx.Tx(), id)
			require.NoError(t, err)
			return values
		}

		// Instance 1 gets the GPU, and a start clears the unmet key of an earlier run.
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances_config (instance_id, key, value) VALUES (1, 'volatile.gpu0.unmet', 'true')`)
		require.NoError(t, err)
		changes, err := ClaimsOf(tx, member.ID, 1).Reconcile(ctx, subject("true", config(1)), placement.IntentStart)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"volatile.gpu0.unmet": ""}, changes)
		assert.NotContains(t, config(1), "volatile.gpu0.unmet")
		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.Contains(t, claim.Devices, "gpu0")

		// A move of instance 2 that requires the GPU is a conflict.
		_, err = ClaimsOf(tx, member.ID, 2).Reconcile(ctx, subject("true", nil), placement.IntentMove)
		assert.True(t, api.StatusErrorCheck(err, http.StatusConflict))
		assert.ErrorIs(t, err, placement.ErrNoEligibleCandidate)

		// A move of instance 2 with a preferred GPU writes no key.
		changes, err = ClaimsOf(tx, member.ID, 2).Reconcile(ctx, subject("false", nil), placement.IntentMove)
		require.NoError(t, err)
		assert.Empty(t, changes)
		assert.NotContains(t, config(2), "volatile.gpu0.unmet")

		// A create of instance 2 with a preferred GPU records the key.
		changes, err = ClaimsOf(tx, member.ID, 2).Reconcile(ctx, subject("false", nil), placement.IntentCreate)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "true"}, changes)
		assert.Equal(t, "true", config(2)["volatile.gpu0.unmet"])

		// An invalid requirement is a bad request.
		invalid := subject("false", nil)
		invalid.ExpandedDevices = deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "mig", "mig.gi": "x"}}
		_, err = ClaimsOf(tx, member.ID, 2).Reconcile(ctx, invalid, placement.IntentStart)
		assert.True(t, api.StatusErrorCheck(err, http.StatusBadRequest))
		return nil
	})
	require.NoError(t, err)
}

func TestInstanceClaimsOn(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	subject := ClaimSubject{
		Type:            instancetype.Container,
		ExpandedDevices: deviceConfig.Devices{"gpu0": {"type": "gpu"}},
	}

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedGPUMember(t, ctx, tx)
		_, err := ClaimsOf(tx, member.ID, 1).Reconcile(ctx, subject, placement.IntentStart)
		require.NoError(t, err)

		// ClaimsOn uses the member row that it receives: the error of instance 2 names that row.
		received := member
		received.Name = "received"
		_, err = ClaimsOn(tx, received, 2).Reconcile(ctx, subject, placement.IntentMove)
		assert.ErrorContains(t, err, `"received"`)

		// ClaimsOf reads the member row in the transaction.
		_, err = ClaimsOf(tx, member.ID, 2).Reconcile(ctx, subject, placement.IntentMove)
		assert.ErrorContains(t, err, `"`+member.Name+`"`)
		return nil
	})
	require.NoError(t, err)
}

// seedGPUClaim gives instance 1 the GPU of member, and returns the claims of instance 1 and of instance 2 on member.
func seedGPUClaim(t *testing.T, ctx context.Context, tx *db.ClusterTx, member db.NodeInfo) (claimed InstanceClaims, unclaimed InstanceClaims) {
	t.Helper()

	rows, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), member.ID, dbCluster.ResourceTypeGPUPhysical)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NoError(t, dbCluster.ClaimUnits(ctx, tx.Tx(), rows[0].ID, 1, 1, "gpu0"))

	return ClaimsOf(tx, member.ID, 1), ClaimsOf(tx, member.ID, 2)
}

func TestInstanceClaimsHold(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	since := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		claimed, unclaimed := seedGPUClaim(t, ctx, tx, seedGPUMember(t, ctx, tx))

		// An instance with a claim gets a hold, and a new hold replaces it.
		require.NoError(t, claimed.Hold(ctx, since))
		heldSince, held, err := claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.True(t, held)
		assert.True(t, since.Equal(heldSince))
		later := since.Add(time.Hour)
		require.NoError(t, claimed.Hold(ctx, later))
		heldSince, _, err = claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.True(t, later.Equal(heldSince))

		// An instance without a claim gets no hold, and loses the hold that it had.
		require.NoError(t, dbCluster.SetInstanceClaimHold(ctx, tx.Tx(), 2, since))
		require.NoError(t, unclaimed.Hold(ctx, since))
		_, held, err = unclaimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.False(t, held)

		// The end of the hold keeps the claim.
		require.NoError(t, claimed.EndHold(ctx))
		_, held, err = claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.False(t, held)
		assert.True(t, mustClaimed(t, ctx, claimed))

		// A release drops the claim and the hold.
		require.NoError(t, claimed.Hold(ctx, since))
		require.NoError(t, claimed.Release(ctx))
		_, held, err = claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.False(t, held)
		assert.False(t, mustClaimed(t, ctx, claimed))
		return nil
	})
	require.NoError(t, err)
}

func TestInstanceClaimsHoldIfMissing(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	before := time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)
	now := before.Add(time.Hour)
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		claimed, unclaimed := seedGPUClaim(t, ctx, tx, seedGPUMember(t, ctx, tx))

		// A claim without a hold gets a hold from now.
		require.NoError(t, claimed.HoldIfMissing(ctx, now))
		heldSince, held, err := claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.True(t, held)
		assert.True(t, now.Equal(heldSince))

		// A claim keeps the hold that it has.
		require.NoError(t, claimed.Hold(ctx, before))
		require.NoError(t, claimed.HoldIfMissing(ctx, now))
		heldSince, _, err = claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.True(t, before.Equal(heldSince))

		// An instance without a claim loses its hold.
		require.NoError(t, dbCluster.SetInstanceClaimHold(ctx, tx.Tx(), 2, before))
		require.NoError(t, unclaimed.HoldIfMissing(ctx, now))
		_, held, err = unclaimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.False(t, held)
		return nil
	})
	require.NoError(t, err)
}

func TestInstanceClaimsExpire(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	since := time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)
	policy := placement.NewHoldPolicy("24H")
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		claimed, unclaimed := seedGPUClaim(t, ctx, tx, seedGPUMember(t, ctx, tx))

		// An instance without a hold releases nothing.
		released, err := unclaimed.Expire(ctx, policy, since.Add(48*time.Hour))
		require.NoError(t, err)
		assert.False(t, released)

		// A hold that did not expire keeps the claim.
		require.NoError(t, claimed.Hold(ctx, since))
		released, err = claimed.Expire(ctx, policy, since.Add(time.Hour))
		require.NoError(t, err)
		assert.False(t, released)
		assert.True(t, mustClaimed(t, ctx, claimed))

		// The claims of the instance on a member that its row does not name keep the hold.
		other, err := tx.CreateNode("member02", "192.0.2.2")
		require.NoError(t, err)
		released, err = ClaimsOf(tx, other, 1).Expire(ctx, policy, since.Add(24*time.Hour))
		require.NoError(t, err)
		assert.False(t, released)
		_, held, err := claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.True(t, held)

		// An expired hold releases the claim and the hold.
		released, err = claimed.Expire(ctx, policy, since.Add(24*time.Hour))
		require.NoError(t, err)
		assert.True(t, released)
		assert.False(t, mustClaimed(t, ctx, claimed))
		_, held, err = claimed.HeldSince(ctx)
		require.NoError(t, err)
		assert.False(t, held)
		return nil
	})
	require.NoError(t, err)
}

// mustClaimed reports whether the instance of claims holds a claim on its member.
func mustClaimed(t *testing.T, ctx context.Context, claims InstanceClaims) bool {
	t.Helper()

	claimed, err := claims.claimed(ctx)
	require.NoError(t, err)
	return claimed
}

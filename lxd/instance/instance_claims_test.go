package instance

import (
	"context"
	"net/http"
	"testing"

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

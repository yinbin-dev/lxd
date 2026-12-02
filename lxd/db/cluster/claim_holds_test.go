package cluster_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/cluster"
)

func TestInstanceClaimHolds(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	since := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		other, err := tx.CreateNode("member02", "192.0.2.2")
		require.NoError(t, err)

		_, err = tx.Tx().ExecContext(ctx, `
INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, 1, 'c1', 2, 0, 1, ''), (2, 1, 'c2', 2, 0, 1, ''), (3, ?, 'c3', 2, 0, 1, '')`, other)
		require.NoError(t, err)

		// An instance without a hold.
		_, ok, err := cluster.GetInstanceClaimHold(ctx, tx.Tx(), 1)
		require.NoError(t, err)
		assert.False(t, ok)

		for id := range int64(3) {
			require.NoError(t, cluster.SetInstanceClaimHold(ctx, tx.Tx(), id+1, since.Add(time.Duration(id)*time.Minute)))
		}

		// A second hold replaces the first.
		require.NoError(t, cluster.SetInstanceClaimHold(ctx, tx.Tx(), 2, since.Add(time.Hour)))
		heldSince, ok, err := cluster.GetInstanceClaimHold(ctx, tx.Tx(), 2)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.True(t, since.Add(time.Hour).Equal(heldSince))

		// The hold of an instance on a member needs an instance row that names the member.
		heldSince, ok, err = cluster.GetInstanceClaimHoldOnNode(ctx, tx.Tx(), 3, other)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.True(t, since.Add(2*time.Minute).Equal(heldSince))
		_, ok, err = cluster.GetInstanceClaimHoldOnNode(ctx, tx.Tx(), 3, 1)
		require.NoError(t, err)
		assert.False(t, ok)

		// The holds of a member come from the member of the instance row.
		holds, err := cluster.GetNodeClaimHolds(ctx, tx.Tx(), 1)
		require.NoError(t, err)
		assert.Len(t, holds, 2)
		assert.True(t, since.Equal(holds[1]))

		require.NoError(t, cluster.DeleteInstanceClaimHold(ctx, tx.Tx(), 1))
		holds, err = cluster.GetNodeClaimHolds(ctx, tx.Tx(), 1)
		require.NoError(t, err)
		assert.Equal(t, []int64{2}, keys(holds))

		// The hold goes with the instance row.
		_, err = tx.Tx().ExecContext(ctx, `DELETE FROM instances WHERE id = 3`)
		require.NoError(t, err)
		holds, err = cluster.GetNodeClaimHolds(ctx, tx.Tx(), other)
		require.NoError(t, err)
		assert.Empty(t, holds)
		return nil
	})
	require.NoError(t, err)
}

// keys returns the keys of holds.
func keys(holds map[int64]time.Time) []int64 {
	out := make([]int64, 0, len(holds))
	for id := range holds {
		out = append(out, id)
	}

	return out
}

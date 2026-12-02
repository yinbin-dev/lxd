package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/entity"
)

func TestMoveIncompleteSamples(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, 1, 'v1', 2, 1, 1, ''), (2, 1, 'c2', 2, 0, 1, '')`)
		require.NoError(t, err)

		// No warning gives no sample.
		samples, err := moveIncompleteSamples(ctx, tx)
		require.NoError(t, err)
		assert.Empty(t, samples)

		// An unresolved warning gives a sample, and a resolved warning gives none.
		err = tx.UpsertWarningLocalNode(ctx, api.ProjectDefaultName, entity.TypeInstance, 1, warningtype.InstanceMoveIncomplete, "The guest runs here")
		require.NoError(t, err)
		err = tx.UpsertWarningLocalNode(ctx, api.ProjectDefaultName, entity.TypeInstance, 2, warningtype.InstanceMoveIncomplete, "The guest runs here")
		require.NoError(t, err)
		_, err = tx.Tx().ExecContext(ctx, `UPDATE warnings SET status = ? WHERE entity_id = 2`, warningtype.StatusResolved)
		require.NoError(t, err)

		samples, err = moveIncompleteSamples(ctx, tx)
		require.NoError(t, err)
		assert.Equal(t, []metrics.Sample{{
			Labels: map[string]string{
				"project": api.ProjectDefaultName,
				"name":    "v1",
				"type":    "virtual-machine",
			},
			Value: 1,
		}}, samples)
		return nil
	})
	require.NoError(t, err)
}

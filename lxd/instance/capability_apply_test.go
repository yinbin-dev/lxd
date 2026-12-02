package instance

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/entity"
)

func TestCapabilityApplyFailed(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	labels := map[string]string{
		"project": api.ProjectDefaultName,
		"name":    "v1",
		"type":    instancetype.VM.String(),
	}

	gauge := func() []metrics.Sample {
		var samples []metrics.Sample
		for _, sample := range metrics.CapabilitySamples()[metrics.CapabilityApplyFailedCPUs] {
			if sample.Labels["name"] == "v1" {
				samples = append(samples, sample)
			}
		}

		return samples
	}

	warnings := func(ctx context.Context, tx *db.ClusterTx) []dbCluster.Warning {
		localName, err := tx.GetLocalNodeName(ctx)
		require.NoError(t, err)

		typeCode := warningtype.InstanceCapabilityApplyFailed
		found, err := dbCluster.GetWarnings(ctx, tx.Tx(), dbCluster.WarningFilter{
			Node:     &localName,
			TypeCode: &typeCode,
		})
		require.NoError(t, err)
		return found
	}

	v1 := CapabilityWarnings{
		Project: api.ProjectDefaultName,
		Name:    "v1",
		Type:    instancetype.VM,
		ID:      7,
	}

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (7, 1, 'v1', 2, 1, 1, '')`)
		require.NoError(t, err)

		// Two records give one warning with a count of 2, and the last value of the gauge.
		err = v1.RecordApplyFailed(ctx, tx, 4, "Failed updating cpu limit")
		require.NoError(t, err)
		err = v1.RecordApplyFailed(ctx, tx, 2, "Failed updating cpu limit")
		require.NoError(t, err)

		found := warnings(ctx, tx)
		require.Len(t, found, 1)
		assert.Equal(t, 2, found[0].Count)
		assert.Equal(t, []metrics.Sample{{Labels: labels, Value: 2}}, gauge())

		// A clear deletes the warning and the series.
		err = v1.ClearApplyFailed(ctx, tx)
		require.NoError(t, err)
		assert.Empty(t, warnings(ctx, tx))
		assert.Empty(t, gauge())

		// A new failure starts with a count of 1.
		err = v1.RecordApplyFailed(ctx, tx, 4, "Failed updating cpu limit")
		require.NoError(t, err)
		found = warnings(ctx, tx)
		require.Len(t, found, 1)
		assert.Equal(t, 1, found[0].Count)

		// An ensure keeps the count of the warning that exists, and sets the gauge.
		err = v1.EnsureApplyFailed(ctx, tx, 3, "The guest does not use all CPUs of its claim")
		require.NoError(t, err)
		found = warnings(ctx, tx)
		require.Len(t, found, 1)
		assert.Equal(t, 1, found[0].Count)
		assert.Equal(t, []metrics.Sample{{Labels: labels, Value: 3}}, gauge())

		// An ensure without a warning records one.
		err = v1.ClearApplyFailed(ctx, tx)
		require.NoError(t, err)
		err = v1.EnsureApplyFailed(ctx, tx, 3, "The guest does not use all CPUs of its claim")
		require.NoError(t, err)
		require.Len(t, warnings(ctx, tx), 1)

		// An ensure with only a resolved warning records a new one with a count of 1.
		err = v1.RecordApplyFailed(ctx, tx, 3, "Failed updating cpu limit")
		require.NoError(t, err)
		found = warnings(ctx, tx)
		require.Len(t, found, 1)
		err = tx.UpdateWarningStatus(found[0].UUID, warningtype.StatusResolved)
		require.NoError(t, err)
		err = v1.EnsureApplyFailed(ctx, tx, 3, "The guest does not use all CPUs of its claim")
		require.NoError(t, err)
		found = warnings(ctx, tx)
		require.Len(t, found, 1)
		assert.Equal(t, warningtype.StatusNew, found[0].Status)
		assert.Equal(t, 1, found[0].Count)
		return nil
	})
	require.NoError(t, err)
}

func TestCapabilityWarningsClear(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	c8 := CapabilityWarnings{
		Project: api.ProjectDefaultName,
		Name:    "c8",
		Type:    instancetype.Container,
		ID:      8,
	}

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (8, 1, 'c8', 2, 0, 1, '')`)
		require.NoError(t, err)

		err = tx.UpsertWarningLocalNode(ctx, api.ProjectDefaultName, entity.TypeInstance, 8, warningtype.InstanceCapabilityClaimFailed, "Failed claiming")
		require.NoError(t, err)
		err = c8.RecordApplyFailed(ctx, tx, 2, "Failed")
		require.NoError(t, err)

		err = c8.Clear(ctx, tx)
		require.NoError(t, err)

		localName, err := tx.GetLocalNodeName(ctx)
		require.NoError(t, err)

		claimFailed, err := c8.warnings(ctx, tx, warningtype.InstanceCapabilityClaimFailed, localName)
		require.NoError(t, err)
		require.Len(t, claimFailed, 1)
		assert.Equal(t, warningtype.StatusResolved, claimFailed[0].Status)

		applyFailed, err := c8.warnings(ctx, tx, warningtype.InstanceCapabilityApplyFailed, localName)
		require.NoError(t, err)
		assert.Empty(t, applyFailed)
		return nil
	})
	require.NoError(t, err)
}

func TestMoveIncomplete(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	v9 := CapabilityWarnings{
		Project: api.ProjectDefaultName,
		Name:    "v9",
		Type:    instancetype.VM,
		ID:      9,
	}

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (9, 1, 'v9', 2, 1, 1, '')`)
		require.NoError(t, err)

		localName, err := tx.GetLocalNodeName(ctx)
		require.NoError(t, err)

		found := func() []dbCluster.Warning {
			warnings, err := v9.warnings(ctx, tx, warningtype.InstanceMoveIncomplete, localName)
			require.NoError(t, err)
			return warnings
		}

		// Two ensures give one warning with a count of 1.
		require.NoError(t, v9.EnsureMoveIncomplete(ctx, tx, "The guest runs here"))
		require.NoError(t, v9.EnsureMoveIncomplete(ctx, tx, "The guest runs here"))
		require.Len(t, found(), 1)
		assert.Equal(t, 1, found()[0].Count)

		// A resolve resolves it, and a new ensure opens it again.
		require.NoError(t, v9.ResolveMoveIncomplete(ctx, tx))
		assert.Equal(t, warningtype.StatusResolved, found()[0].Status)
		require.NoError(t, v9.EnsureMoveIncomplete(ctx, tx, "The guest runs here"))
		assert.Equal(t, warningtype.StatusNew, found()[0].Status)
		return nil
	})
	require.NoError(t, err)
}

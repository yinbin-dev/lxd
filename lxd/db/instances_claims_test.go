//go:build linux && cgo && !agent

package db_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/cluster"
)

func TestDeleteInstanceReleasesClaims(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		nodeID, err := tx.CreateNode("member01", "192.0.2.1")
		require.NoError(t, err)

		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (7, ?, 'c1', 2, 0, 1, '')`, nodeID)
		require.NoError(t, err)

		err = cluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), nodeID, []cluster.CPURow{{CPU: 0, Pool: cluster.ResourceTypeCPUDedicated}}, nil)
		require.NoError(t, err)

		err = cluster.ClaimDedicatedCPUs(ctx, tx.Tx(), nodeID, 7, []int64{0})
		require.NoError(t, err)

		err = tx.DeleteInstance(ctx, "default", "c1")
		require.NoError(t, err)

		hasClaims, err := cluster.NodeHasCPUClaims(ctx, tx.Tx(), nodeID)
		require.NoError(t, err)
		assert.False(t, hasClaims)
		return nil
	})
	require.NoError(t, err)
}

func TestClearNodeReleasesClaims(t *testing.T) {
	testCluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		nodeID, err := tx.CreateNode("member01", "192.0.2.1")
		require.NoError(t, err)

		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (7, ?, 'c1', 2, 0, 1, '')`, nodeID)
		require.NoError(t, err)

		err = cluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), nodeID, []cluster.CPURow{{CPU: 0, Pool: cluster.ResourceTypeCPUDedicated}}, nil)
		require.NoError(t, err)

		err = cluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), nodeID, []cluster.InventoryRow{{ResourceType: cluster.ResourceTypeNICAccel, GroupKey: "numa0", Capacity: 1}})
		require.NoError(t, err)

		rows, err := cluster.GetNodeResourceInventory(ctx, tx.Tx(), nodeID)
		require.NoError(t, err)
		require.Len(t, rows, 1)

		err = cluster.ClaimDedicatedCPUs(ctx, tx.Tx(), nodeID, 7, []int64{0})
		require.NoError(t, err)

		err = cluster.ClaimUnits(ctx, tx.Tx(), rows[0].ID, 1, 7, "eth0")
		require.NoError(t, err)

		err = tx.ClearNode(ctx, nodeID)
		require.NoError(t, err)

		hasClaims, err := cluster.NodeHasCPUClaims(ctx, tx.Tx(), nodeID)
		require.NoError(t, err)
		assert.False(t, hasClaims)

		usage, err := cluster.GetNodeResourceUsage(ctx, tx.Tx(), nodeID)
		require.NoError(t, err)
		assert.Empty(t, usage)
		return nil
	})
	require.NoError(t, err)
}

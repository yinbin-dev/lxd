package instance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
)

// seedGPUMember adds a member with one physical GPU, and container rows 1 and 2 on it.
func seedGPUMember(t *testing.T, ctx context.Context, tx *db.ClusterTx) db.NodeInfo {
	t.Helper()

	id, err := tx.CreateNode("member01", "192.0.2.1")
	require.NoError(t, err)

	err = dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeGPUPhysical, GroupKey: "10de:2331@numa0", Capacity: 1, Attributes: `{"vendor":"10de","product":"2331"}`,
	}})
	require.NoError(t, err)

	for i := range 2 {
		_, err = tx.Tx().ExecContext(ctx, fmt.Sprintf(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (%d, %d, 'c%d', 2, 0, 1, '')`, i+1, id, i+1))
		require.NoError(t, err)
	}

	return db.NodeInfo{ID: id, Name: "member01", Address: "192.0.2.1"}
}

func TestClaimError(t *testing.T) {
	tests := []struct {
		err    error
		status int
	}{
		{err: fmt.Errorf("Failed claiming: %w", placement.ErrNoEligibleCandidate), status: http.StatusConflict},
		{err: placement.ErrRunningVMPoolChange, status: http.StatusBadRequest},
		{err: placement.ErrCPUsOnNewNUMANode, status: http.StatusBadRequest},
	}

	for _, test := range tests {
		err := claimError(test.err)
		assert.True(t, api.StatusErrorCheck(err, test.status), test.err.Error())
		assert.ErrorIs(t, err, test.err)
	}

	other := errors.New("Failed reading")
	assert.Equal(t, other, claimError(other))
}

func TestUnmetKeys(t *testing.T) {
	config := map[string]string{"volatile.gpu0.unmet": "true", "volatile.nic0.unmet": "true", "limits.cpu": "2"}
	assert.Equal(t, map[string]string{"limits.cpu": "2"}, withoutUnmetKeys(config))

	changes := withStaleUnmetKeysCleared(config, map[string]string{"volatile.gpu0.unmet": "true"})
	assert.Equal(t, map[string]string{"volatile.gpu0.unmet": "true", "volatile.nic0.unmet": ""}, changes)
	assert.Equal(t, map[string]string{"volatile.gpu0.unmet": ""}, withStaleUnmetKeysCleared(map[string]string{"volatile.gpu0.unmet": "true"}, nil))
}

//go:build linux && cgo && !agent

package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/query"
)

// Node database objects automatically initialize their schema as needed.
func TestNode_Schema(t *testing.T) {
	node, cleanup := db.NewTestNode(t)
	defer cleanup()

	// The underlying node-level database has exactly one row in the schema
	// table.
	db := node.DB()
	tx, err := db.Begin()
	require.NoError(t, err)
	n, err := query.Count(context.Background(), tx, "schema", "")
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	assert.NoError(t, tx.Commit())
	assert.NoError(t, db.Close())
}

// A gRPC SQL connection is established when starting to interact with the
// cluster database.
func TestCluster_Setup(t *testing.T) {
	cluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	// The underlying node-level database has exactly one row in the schema
	// table.
	db := cluster.DB()
	tx, err := db.Begin()
	require.NoError(t, err)
	n, err := query.Count(context.Background(), tx, "schema", "")
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	assert.NoError(t, tx.Commit())
	assert.NoError(t, db.Close())
}

// The functions that a transaction adds with OnCommit run once after the commit, and not after a rollback.
func TestCluster_TransactionOnCommit(t *testing.T) {
	cluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	runs := 0
	err := cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		tx.OnCommit(func() { runs++ })
		assert.Equal(t, 0, runs)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 1, runs)

	err = cluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		tx.OnCommit(func() { runs++ })
		return errors.New("Rollback")
	})
	require.Error(t, err)
	assert.Equal(t, 1, runs)
}

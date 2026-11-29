//go:build linux && cgo && !agent

package db

import (
	"database/sql"
)

// NodeTx models a single interaction with a LXD node-local database.
//
// It wraps low-level sql.Tx objects and offers a high-level API to fetch and
// update data.
type NodeTx struct {
	tx *sql.Tx // Handle to a transaction in the node-level SQLite database.
}

// ClusterTx models a single interaction with a LXD cluster database.
//
// It wraps low-level sql.Tx objects and offers a high-level API to fetch and
// update data.
type ClusterTx struct {
	tx       *sql.Tx  // Handle to a transaction in the cluster dqlite database.
	nodeID   int64    // Node ID of this LXD instance.
	onCommit []func() // The functions that run after the transaction commits.
}

// OnCommit adds f to the functions that run after the transaction commits. A rollback or a retry of the
// transaction drops them.
func (c *ClusterTx) OnCommit(f func()) {
	c.onCommit = append(c.onCommit, f)
}

// Tx retrieves the underlying transaction on the cluster database.
func (c *ClusterTx) Tx() *sql.Tx {
	return c.tx
}

// NodeID sets the node NodeID associated with this cluster transaction.
func (c *ClusterTx) NodeID(id int64) {
	c.nodeID = id
}

// GetNodeID gets the ID of the node associated with this cluster transaction.
func (c *ClusterTx) GetNodeID() int64 {
	return c.nodeID
}

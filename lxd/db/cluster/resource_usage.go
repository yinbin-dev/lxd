//go:build linux && cgo && !agent

package cluster

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/canonical/lxd/lxd/db/query"
)

// GetNodeResourceUsage returns, for each inventory row of member nodeID, the sum of the quantities of its usage rows.
// A row without usage has no entry.
func GetNodeResourceUsage(ctx context.Context, tx *sql.Tx, nodeID int64) (map[int64]int64, error) {
	usage := map[int64]int64{}
	err := query.Scan(ctx, tx, `
SELECT u.node_resource_inventory_id, SUM(u.quantity)
  FROM instance_resource_usage u
  JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
 WHERE inv.node_id = ?
 GROUP BY u.node_resource_inventory_id`, func(scan func(dest ...any) error) error {
		var id, quantity int64
		err := scan(&id, &quantity)
		if err != nil {
			return err
		}

		usage[id] = quantity
		return nil
	}, nodeID)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the resource usage of member %d: %w", nodeID, err)
	}

	return usage, nil
}

// Limit returns the number of units that placement can give out from the row: capacity × overcommit / 100, rounded
// down.
func (r InventoryRow) Limit() int64 {
	return r.Capacity * r.Overcommit / 100
}

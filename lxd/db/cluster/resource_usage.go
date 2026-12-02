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
	return getResourceUsage(ctx, tx, idArgs([]int64{nodeID}))
}

// Limit returns the number of units that placement can give out from the row: capacity × overcommit / 100, rounded
// down.
func (r InventoryRow) Limit() int64 {
	return r.Capacity * r.Overcommit / 100
}

// releaseClaims deletes the usage rows that match usageWhere, and clears the holder of the dedicated CPUs that match
// cpuWhere. Each SQL condition takes its own arguments.
func releaseClaims(ctx context.Context, tx *sql.Tx, usageWhere string, usageArgs []any, cpuWhere string, cpuArgs []any) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM instance_resource_usage WHERE `+usageWhere, usageArgs...)
	if err != nil {
		return fmt.Errorf("Failed releasing the units: %w", err)
	}

	_, err = tx.ExecContext(ctx, `UPDATE nodes_cpus SET instance_id = NULL WHERE `+cpuWhere, cpuArgs...)
	if err != nil {
		return fmt.Errorf("Failed releasing the dedicated CPUs: %w", err)
	}

	return nil
}

// ClaimDedicatedCPUs makes instanceID the holder of the free dedicated CPUs cpus of member nodeID. It fails when
// one of the CPUs is not a free dedicated CPU.
func ClaimDedicatedCPUs(ctx context.Context, tx *sql.Tx, nodeID int64, instanceID int64, cpus []int64) error {
	if len(cpus) == 0 {
		return nil
	}

	args := []any{instanceID, nodeID, ResourceTypeCPUDedicated}
	for _, cpu := range cpus {
		args = append(args, cpu)
	}

	result, err := tx.ExecContext(ctx, `
UPDATE nodes_cpus SET instance_id = ?
 WHERE node_id = ? AND resource_type_id = ? AND instance_id IS NULL AND cpu IN `+query.Params(len(cpus)), args...)
	if err != nil {
		return fmt.Errorf("Failed claiming dedicated CPUs: %w", err)
	}

	count, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if count != int64(len(cpus)) {
		return fmt.Errorf("Failed claiming dedicated CPUs: %d of %d CPUs are free", count, len(cpus))
	}

	return nil
}

// ClaimUnits adds a usage row of quantity units of inventory row inventoryID for instanceID and device. The write is
// guarded: it fails when quantity is less than 1, or when the row has no headroom for quantity after the current usage.
func ClaimUnits(ctx context.Context, tx *sql.Tx, inventoryID int64, quantity int64, instanceID int64, device string) error {
	if quantity < 1 {
		return fmt.Errorf("Failed claiming inventory row %d: invalid quantity %d", inventoryID, quantity)
	}

	result, err := tx.ExecContext(ctx, `
INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device)
SELECT inv.id, ?, ?, ?
  FROM nodes_resource_inventory inv
 WHERE inv.id = ?
   AND (SELECT COALESCE(SUM(u.quantity), 0)
          FROM instance_resource_usage u WHERE u.node_resource_inventory_id = inv.id) + ?
       <= inv.capacity * inv.overcommit / 100`, quantity, instanceID, device, inventoryID, quantity)
	if err != nil {
		return fmt.Errorf("Failed claiming inventory row %d: %w", inventoryID, err)
	}

	count, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if count != 1 {
		return fmt.Errorf("Failed claiming inventory row %d: no headroom for %d units", inventoryID, quantity)
	}

	return nil
}

// ReleaseNodeInstanceClaims deletes the usage rows of each instance on member nodeID, and clears the holder of their
// dedicated CPUs. The claims of the instances on other members are included.
func ReleaseNodeInstanceClaims(ctx context.Context, tx *sql.Tx, nodeID int64) error {
	instances := `instance_id IN (SELECT id FROM instances WHERE node_id = ?)`
	return releaseClaims(ctx, tx, instances, []any{nodeID}, instances, []any{nodeID})
}

// ReleaseInstanceClaims deletes the usage rows of instanceID, and clears the holder of its dedicated CPUs.
func ReleaseInstanceClaims(ctx context.Context, tx *sql.Tx, instanceID int64) error {
	return releaseClaims(ctx, tx, `instance_id = ?`, []any{instanceID}, `instance_id = ?`, []any{instanceID})
}

// ReleaseInstanceClaimsOffNode releases the claims of instanceID on each member other than nodeID: the usage rows of
// their inventory, and the dedicated CPUs that the instance holds there.
func ReleaseInstanceClaimsOffNode(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64) error {
	return releaseClaims(ctx, tx,
		`instance_id = ? AND node_resource_inventory_id IN (SELECT id FROM nodes_resource_inventory WHERE node_id != ?)`, []any{instanceID, nodeID},
		`instance_id = ? AND node_id != ?`, []any{instanceID, nodeID})
}

// GetInstanceClaimNodesOffNode returns the members, other than nodeID, where instanceID holds usage rows or dedicated
// CPUs.
func GetInstanceClaimNodesOffNode(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64) ([]int64, error) {
	return selectIDs(ctx, tx, `
SELECT inv.node_id FROM instance_resource_usage u
  JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
 WHERE u.instance_id = ? AND inv.node_id != ?
UNION
SELECT node_id FROM nodes_cpus WHERE instance_id = ? AND node_id != ?
ORDER BY 1`, instanceID, nodeID, instanceID, nodeID)
}

// GetForeignInstanceClaims returns the instances that hold usage rows or dedicated CPUs on member nodeID, and whose
// instance row names a different member. A move that did not finish leaves such claims on its target.
func GetForeignInstanceClaims(ctx context.Context, tx *sql.Tx, nodeID int64) ([]int64, error) {
	return selectIDs(ctx, tx, `
SELECT u.instance_id FROM instance_resource_usage u
  JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
  JOIN instances i ON i.id = u.instance_id
 WHERE inv.node_id = ? AND i.node_id != ?
UNION
SELECT c.instance_id FROM nodes_cpus c
  JOIN instances i ON i.id = c.instance_id
 WHERE c.node_id = ? AND i.node_id != ?
ORDER BY 1`, nodeID, nodeID, nodeID, nodeID)
}

// selectIDs returns the first column of the rows of stmt with args.
func selectIDs(ctx context.Context, tx *sql.Tx, stmt string, args ...any) ([]int64, error) {
	ids := []int64{}
	err := query.Scan(ctx, tx, stmt, func(scan func(dest ...any) error) error {
		var id int64
		err := scan(&id)
		if err != nil {
			return err
		}

		ids = append(ids, id)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}

	return ids, nil
}

// ReleaseInstanceClaimsOnNode releases the claims of instanceID on member nodeID: the usage rows of its inventory, and
// the dedicated CPUs that the instance holds there.
func ReleaseInstanceClaimsOnNode(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64) error {
	return releaseClaims(ctx, tx,
		`instance_id = ? AND node_resource_inventory_id IN (SELECT id FROM nodes_resource_inventory WHERE node_id = ?)`, []any{instanceID, nodeID},
		`instance_id = ? AND node_id = ?`, []any{instanceID, nodeID})
}

// ReleaseInstanceDeviceClaim deletes the usage rows of instanceID for device on member nodeID. A move can hold rows of
// the instance on a different member at the same time.
func ReleaseInstanceDeviceClaim(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64, device string) error {
	_, err := tx.ExecContext(ctx, `
DELETE FROM instance_resource_usage
 WHERE instance_id = ? AND device = ?
   AND node_resource_inventory_id IN (SELECT id FROM nodes_resource_inventory WHERE node_id = ?)`, instanceID, device, nodeID)
	if err != nil {
		return fmt.Errorf("Failed releasing the unit of device %q of instance %d: %w", device, instanceID, err)
	}

	return nil
}

// ReleaseInstanceCPUClaim releases the CPU claim of instanceID on member nodeID: its shared CPU capacity and its
// dedicated CPUs there.
func ReleaseInstanceCPUClaim(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64) error {
	return releaseClaims(ctx, tx,
		`instance_id = ? AND device = '' AND node_resource_inventory_id IN (SELECT id FROM nodes_resource_inventory WHERE resource_type_id = ? AND node_id = ?)`, []any{instanceID, ResourceTypeCPUShared, nodeID},
		`instance_id = ? AND node_id = ?`, []any{instanceID, nodeID})
}

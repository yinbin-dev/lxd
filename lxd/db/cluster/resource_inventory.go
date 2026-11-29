//go:build linux && cgo && !agent

package cluster

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/canonical/lxd/lxd/db/query"
)

// InventoryRow is one row of the nodes_resource_inventory table.
type InventoryRow struct {
	ID           int64
	NodeID       int64
	ResourceType ResourceType
	GroupKey     string
	PCIAddress   string
	MIGGI        *int64
	MIGCI        *int64
	NUMANode     int64
	Capacity     int64
	Overcommit   int64 // A whole percentage. 100 is no overcommit.
	Attributes   string
}

// deviceResourceTypes are the resource types that discovery writes at each daemon startup.
var deviceResourceTypes = []ResourceType{
	ResourceTypeGPUMIG,
	ResourceTypeGPUPhysical,
	ResourceTypeGPUSRIOV,
	ResourceTypeNICAccel,
}

// ReplaceNodeDeviceInventory makes the GPU and NIC inventory rows of member nodeID equal to rows. It writes only the
// rows that differ from the stored rows. A row that discovery no longer reports is deleted when no usage row refers to
// it, and gets a capacity of 0 if not.
func ReplaceNodeDeviceInventory(ctx context.Context, tx *sql.Tx, nodeID int64, rows []InventoryRow) error {
	type rowKey struct {
		resourceType ResourceType
		groupKey     string
	}

	existing, err := GetNodeResourceInventory(ctx, tx, nodeID, deviceResourceTypes...)
	if err != nil {
		return err
	}

	stored := make(map[rowKey]InventoryRow, len(existing))
	for _, row := range existing {
		stored[rowKey{resourceType: row.ResourceType, groupKey: row.GroupKey}] = row
	}

	reported := make(map[rowKey]bool, len(rows))
	changed := make([]InventoryRow, 0, len(rows))
	for _, row := range rows {
		if !isDeviceResourceType(row.ResourceType) {
			return fmt.Errorf("Resource type %d is not a device resource type", row.ResourceType)
		}

		if row.Attributes == "" {
			row.Attributes = "{}"
		}

		if row.Overcommit == 0 {
			row.Overcommit = 100
		}

		key := rowKey{resourceType: row.ResourceType, groupKey: row.GroupKey}
		reported[key] = true
		old, ok := stored[key]
		row.ID = old.ID
		row.NodeID = old.NodeID
		if ok && reflect.DeepEqual(old, row) {
			continue
		}

		changed = append(changed, row)
	}

	err = execValues(ctx, tx, `
INSERT INTO nodes_resource_inventory
    (node_id, resource_type_id, group_key, pci_address, mig_gi, mig_ci, numa_node, capacity, overcommit, attributes)`, `
ON CONFLICT (node_id, resource_type_id, group_key) DO UPDATE SET
    pci_address = excluded.pci_address,
    mig_gi = excluded.mig_gi,
    mig_ci = excluded.mig_ci,
    numa_node = excluded.numa_node,
    capacity = excluded.capacity,
    overcommit = excluded.overcommit,
    attributes = excluded.attributes`, changed, func(row InventoryRow) []any {
		return []any{nodeID, row.ResourceType, row.GroupKey, row.PCIAddress, row.MIGGI, row.MIGCI, row.NUMANode, row.Capacity, row.Overcommit, row.Attributes}
	})
	if err != nil {
		return fmt.Errorf("Failed writing the device inventory of member %d: %w", nodeID, err)
	}

	stale := []int64{}
	for _, row := range existing {
		if !reported[rowKey{resourceType: row.ResourceType, groupKey: row.GroupKey}] {
			stale = append(stale, row.ID)
		}
	}

	if len(stale) == 0 {
		return nil
	}

	_, err = tx.ExecContext(ctx, `
DELETE FROM nodes_resource_inventory
 WHERE id IN `+query.IntParams(stale...)+`
   AND NOT EXISTS (SELECT 1 FROM instance_resource_usage u WHERE u.node_resource_inventory_id = nodes_resource_inventory.id)`)
	if err != nil {
		return fmt.Errorf("Failed deleting the stale device inventory of member %d: %w", nodeID, err)
	}

	_, err = tx.ExecContext(ctx, `UPDATE nodes_resource_inventory SET capacity = 0 WHERE capacity != 0 AND id IN `+query.IntParams(stale...))
	if err != nil {
		return fmt.Errorf("Failed clearing the capacity of the stale device inventory of member %d: %w", nodeID, err)
	}

	return nil
}

// GetNodeResourceInventory returns the inventory rows of member nodeID with one of the resource types, or all rows when
// no resource type is given.
func GetNodeResourceInventory(ctx context.Context, tx *sql.Tx, nodeID int64, resourceTypes ...ResourceType) ([]InventoryRow, error) {
	stmt := `
SELECT id, node_id, resource_type_id, group_key, pci_address, mig_gi, mig_ci, numa_node, capacity, overcommit, attributes
  FROM nodes_resource_inventory
 WHERE node_id = ?`
	args := []any{nodeID}
	if len(resourceTypes) > 0 {
		stmt += " AND resource_type_id IN " + query.Params(len(resourceTypes))
		for _, resourceType := range resourceTypes {
			args = append(args, resourceType)
		}
	}

	stmt += " ORDER BY resource_type_id, group_key"

	return scanInventoryRows(ctx, tx, stmt, args...)
}

// GetClusterResourceInventory returns the inventory rows of all members by member ID, and for each inventory row with
// usage the sum of the quantities of its usage rows.
func GetClusterResourceInventory(ctx context.Context, tx *sql.Tx) (map[int64][]InventoryRow, map[int64]int64, error) {
	rows, err := scanInventoryRows(ctx, tx, `
SELECT id, node_id, resource_type_id, group_key, pci_address, mig_gi, mig_ci, numa_node, capacity, overcommit, attributes
  FROM nodes_resource_inventory
 ORDER BY node_id, resource_type_id, group_key`)
	if err != nil {
		return nil, nil, err
	}

	byNode := map[int64][]InventoryRow{}
	for _, row := range rows {
		byNode[row.NodeID] = append(byNode[row.NodeID], row)
	}

	usage := map[int64]int64{}
	err = query.Scan(ctx, tx, `
SELECT node_resource_inventory_id, SUM(quantity) FROM instance_resource_usage GROUP BY node_resource_inventory_id`,
		func(scan func(dest ...any) error) error {
			var id, quantity int64
			err := scan(&id, &quantity)
			if err != nil {
				return err
			}

			usage[id] = quantity
			return nil
		})
	if err != nil {
		return nil, nil, fmt.Errorf("Failed reading the resource usage of the members: %w", err)
	}

	return byNode, usage, nil
}

// scanInventoryRows runs stmt and returns its rows of the nodes_resource_inventory table.
func scanInventoryRows(ctx context.Context, tx *sql.Tx, stmt string, args ...any) ([]InventoryRow, error) {
	var rows []InventoryRow
	err := query.Scan(ctx, tx, stmt, func(scan func(dest ...any) error) error {
		var row InventoryRow
		err := scan(&row.ID, &row.NodeID, &row.ResourceType, &row.GroupKey, &row.PCIAddress, &row.MIGGI, &row.MIGCI,
			&row.NUMANode, &row.Capacity, &row.Overcommit, &row.Attributes)
		if err != nil {
			return err
		}

		rows = append(rows, row)
		return nil
	}, args...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the resource inventory: %w", err)
	}

	return rows, nil
}

// maxStatementParams is the largest number of parameters that execValues binds in one statement.
const maxStatementParams = 999

// execValues runs the statement prefix, a VALUES clause with one tuple for each item of rows, and suffix. It runs one
// statement for each batch of rows, so that no statement binds more than maxStatementParams parameters. values gives
// the parameters of one row, and all rows have the same number of parameters.
func execValues[T any](ctx context.Context, tx *sql.Tx, prefix string, suffix string, rows []T, values func(T) []any) error {
	if len(rows) == 0 {
		return nil
	}

	columns := max(1, len(values(rows[0])))
	tuple := query.Params(columns)
	for batch := range slices.Chunk(rows, max(1, maxStatementParams/columns)) {
		tuples := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*columns)
		for _, row := range batch {
			tuples = append(tuples, tuple)
			args = append(args, values(row)...)
		}

		_, err := tx.ExecContext(ctx, prefix+"\nVALUES "+strings.Join(tuples, ", ")+suffix, args...)
		if err != nil {
			return err
		}
	}

	return nil
}

// isDeviceResourceType reports whether resourceType is one of deviceResourceTypes.
func isDeviceResourceType(resourceType ResourceType) bool {
	return slices.Contains(deviceResourceTypes, resourceType)
}

// ResourceTypeName returns the name of resourceType in the resource_types table.
func ResourceTypeName(resourceType ResourceType) string {
	name, ok := resourceTypeNames[resourceType]
	if !ok {
		return fmt.Sprintf("unknown_%d", resourceType)
	}

	return name
}

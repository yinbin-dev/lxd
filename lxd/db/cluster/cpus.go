//go:build linux && cgo && !agent

package cluster

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/canonical/lxd/lxd/db/query"
)

// CPURow is one row of the nodes_cpus table.
type CPURow struct {
	CPU         int64
	Core        int64 // The lowest CPU number of the physical core of the CPU.
	L2Domain    int64 // The lowest CPU number of the CPUs of the NUMA node that share the L2 cache.
	CacheDomain int64 // The lowest CPU number of the CPUs of the NUMA node that share the last-level cache.
	NUMANode    int64
	Pool        ResourceType // ResourceTypeCPUDedicated, ResourceTypeCPUShared, ResourceTypeCPUReserved, or ResourceTypeCPUExcluded.
	InstanceID  *int64       // The holder of a dedicated CPU, or nil.
}

// ReplaceNodeCPUClassification writes the CPU classification of member nodeID: one nodes_cpus row for each CPU, and
// one cpu_shared inventory row for each NUMA node. It removes the earlier classification of the member. It fails when
// an instance holds a CPU claim on the member.
func ReplaceNodeCPUClassification(ctx context.Context, tx *sql.Tx, nodeID int64, cpus []CPURow, shared []InventoryRow) error {
	for _, row := range shared {
		if row.ResourceType != ResourceTypeCPUShared {
			return fmt.Errorf("Resource type %d is not %q", row.ResourceType, ResourceTypeName(ResourceTypeCPUShared))
		}
	}

	hasClaims, err := NodeHasCPUClaims(ctx, tx, nodeID)
	if err != nil {
		return err
	}

	if hasClaims {
		return fmt.Errorf("Failed replacing the CPU classification of member %d: an instance holds a CPU claim on the member", nodeID)
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM nodes_cpus WHERE node_id = ?`, nodeID)
	if err != nil {
		return fmt.Errorf("Failed deleting the CPUs of member %d: %w", nodeID, err)
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM nodes_resource_inventory WHERE node_id = ? AND resource_type_id = ?`, nodeID, ResourceTypeCPUShared)
	if err != nil {
		return fmt.Errorf("Failed deleting the shared CPU inventory of member %d: %w", nodeID, err)
	}

	err = execValues(ctx, tx, `INSERT INTO nodes_cpus (node_id, cpu, core, l2_domain, cache_domain, numa_node, resource_type_id)`, "", cpus, func(cpu CPURow) []any {
		return []any{nodeID, cpu.CPU, cpu.Core, cpu.L2Domain, cpu.CacheDomain, cpu.NUMANode, cpu.Pool}
	})
	if err != nil {
		return fmt.Errorf("Failed writing the CPUs of member %d: %w", nodeID, err)
	}

	err = execValues(ctx, tx, `INSERT INTO nodes_resource_inventory (node_id, resource_type_id, group_key, numa_node, capacity, overcommit)`, "", shared, func(row InventoryRow) []any {
		return []any{nodeID, ResourceTypeCPUShared, row.GroupKey, row.NUMANode, row.Capacity, row.Overcommit}
	})
	if err != nil {
		return fmt.Errorf("Failed writing the shared CPU inventory of member %d: %w", nodeID, err)
	}

	return nil
}

// GetNodeCPUs returns the nodes_cpus rows of member nodeID, by CPU number.
func GetNodeCPUs(ctx context.Context, tx *sql.Tx, nodeID int64) ([]CPURow, error) {
	var cpus []CPURow
	err := query.Scan(ctx, tx, `
SELECT cpu, core, l2_domain, cache_domain, numa_node, resource_type_id, instance_id FROM nodes_cpus WHERE node_id = ? ORDER BY cpu`,
		func(scan func(dest ...any) error) error {
			var cpu CPURow
			err := scan(&cpu.CPU, &cpu.Core, &cpu.L2Domain, &cpu.CacheDomain, &cpu.NUMANode, &cpu.Pool, &cpu.InstanceID)
			if err != nil {
				return err
			}

			cpus = append(cpus, cpu)
			return nil
		}, nodeID)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the CPUs of member %d: %w", nodeID, err)
	}

	return cpus, nil
}

// GetClusterCPUs returns the nodes_cpus rows of all members by member ID, by CPU number.
func GetClusterCPUs(ctx context.Context, tx *sql.Tx) (map[int64][]CPURow, error) {
	cpus := map[int64][]CPURow{}
	err := query.Scan(ctx, tx, `
SELECT node_id, cpu, core, l2_domain, cache_domain, numa_node, resource_type_id, instance_id FROM nodes_cpus ORDER BY node_id, cpu`,
		func(scan func(dest ...any) error) error {
			var nodeID int64
			var cpu CPURow
			err := scan(&nodeID, &cpu.CPU, &cpu.Core, &cpu.L2Domain, &cpu.CacheDomain, &cpu.NUMANode, &cpu.Pool, &cpu.InstanceID)
			if err != nil {
				return err
			}

			cpus[nodeID] = append(cpus[nodeID], cpu)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("Failed reading the CPUs of the members: %w", err)
	}

	return cpus, nil
}

// NodeHasCPUClaims reports whether an instance holds a dedicated CPU or shared CPU capacity on member nodeID.
func NodeHasCPUClaims(ctx context.Context, tx *sql.Tx, nodeID int64) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM nodes_cpus WHERE node_id = ? AND instance_id IS NOT NULL)
     + (SELECT COUNT(*) FROM instance_resource_usage u
          JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
         WHERE inv.node_id = ? AND inv.resource_type_id = ?)`, nodeID, nodeID, ResourceTypeCPUShared).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("Failed counting the CPU claims of member %d: %w", nodeID, err)
	}

	return count > 0, nil
}

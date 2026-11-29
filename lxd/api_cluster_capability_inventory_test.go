package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// seedCapabilityInventory gives the local member of a test cluster one GPU, two dedicated CPUs and two shared CPUs on
// NUMA node 0, and an instance 1 that holds the GPU, one dedicated CPU, and one unit of shared capacity.
func seedCapabilityInventory(t *testing.T, ctx context.Context, tx *db.ClusterTx) db.NodeInfo {
	t.Helper()

	nodeID := tx.GetNodeID()
	err := dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), nodeID, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		GroupKey:     "10de:2331@numa0",
		Capacity:     1,
		Attributes:   `{"vendor":"10de","product":"2331"}`,
	}})
	require.NoError(t, err)

	cpus := make([]dbCluster.CPURow, 0, 4)
	for cpu := range int64(4) {
		pool := dbCluster.ResourceTypeCPUDedicated
		if cpu >= 2 {
			pool = dbCluster.ResourceTypeCPUShared
		}

		cpus = append(cpus, dbCluster.CPURow{
			CPU:  cpu,
			Core: cpu,
			Pool: pool,
		})
	}

	err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), nodeID, cpus, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeCPUShared,
		GroupKey:     "numa0",
		Capacity:     2,
		Overcommit:   200,
	}})
	require.NoError(t, err)

	_, err = tx.Tx().ExecContext(ctx, fmt.Sprintf(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, %d, 'c1', 2, 0, 1, '')`, nodeID))
	require.NoError(t, err)

	_, err = tx.Tx().ExecContext(ctx, `UPDATE nodes_cpus SET instance_id = 1 WHERE node_id = ? AND cpu = 0`, nodeID)
	require.NoError(t, err)

	rows, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), nodeID)
	require.NoError(t, err)
	for _, row := range rows {
		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO instance_resource_usage (node_resource_inventory_id, quantity, instance_id, device) VALUES (?, 1, 1, '')`, row.ID)
		require.NoError(t, err)
	}

	member, err := tx.GetNodeByID(ctx, nodeID)
	require.NoError(t, err)
	return member
}

func TestMemberCapabilities(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedCapabilityInventory(t, ctx, tx)

		inventory, usage, err := dbCluster.GetClusterResourceInventory(ctx, tx.Tx())
		require.NoError(t, err)

		cpus, err := dbCluster.GetClusterCPUs(ctx, tx.Tx())
		require.NoError(t, err)

		capabilities := memberCapabilities(member, inventory[member.ID], usage, cpus[member.ID])
		assert.Equal(t, member.Name, capabilities.Member)

		resources := map[string][2]int64{}
		for _, resource := range capabilities.Resources {
			resources[resource.Type] = [2]int64{resource.Limit, resource.Used}
		}

		assert.Equal(t, [2]int64{1, 1}, resources["gpu_physical"])
		assert.Equal(t, [2]int64{4, 1}, resources["cpu_shared"])

		held := 0
		for _, cpu := range capabilities.CPUs {
			if cpu.Held {
				held++
				assert.Equal(t, "cpu_dedicated", cpu.Pool)
			}
		}

		assert.Len(t, capabilities.CPUs, 4)
		assert.Equal(t, 1, held)
		return nil
	})
	require.NoError(t, err)
}

func TestCapabilityMetrics(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		seedCapabilityInventory(t, ctx, tx)

		set, err := capabilityMetrics(ctx, tx)
		require.NoError(t, err)

		out := set.String()
		for _, line := range []string{
			`lxd_capability_units_total{resource_type="gpu_physical"} 1`,
			`lxd_capability_units_available{resource_type="gpu_physical"} 0`,
			`lxd_capability_units_total{resource_type="cpu_shared"} 4`,
			`lxd_capability_units_available{resource_type="cpu_shared"} 3`,
			`lxd_capability_units_total{resource_type="cpu_dedicated"} 2`,
			`lxd_capability_units_available{resource_type="cpu_dedicated"} 1`,
			`lxd_cpu_shared_capacity{numa_node="0"} 4`,
			`lxd_cpu_shared_allocated{numa_node="0"} 1`,
		} {
			assert.Contains(t, out, line)
		}

		return nil
	})
	require.NoError(t, err)
}

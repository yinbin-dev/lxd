package filters

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

// testMember describes the inventory of one member of a capability test.
type testMember struct {
	name    string
	config  map[string]string
	devices []dbCluster.InventoryRow

	// dedicated and shared are the dedicated cores and the shared CPUs on each NUMA node. Each dedicated core has
	// two CPUs, and each cache domain has four cores. An empty slice means that the member has no classification.
	dedicated []int
	shared    []int

	// overcommit is the shared overcommit as a whole percentage. 0 means 100.
	overcommit int64
}

// physicalGPUs returns a gpu_physical inventory row with count GPUs of one model on node.
func physicalGPUs(node int64, count int64) dbCluster.InventoryRow {
	return dbCluster.InventoryRow{
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		GroupKey:     fmt.Sprintf("10de:2331@numa%d", node),
		NUMANode:     node,
		Capacity:     count,
		Attributes:   `{"vendor":"10de","product":"2331"}`,
	}
}

// nicVFs returns a nic_accel inventory row with count VFs on node.
func nicVFs(node int64, count int64) dbCluster.InventoryRow {
	return dbCluster.InventoryRow{ResourceType: dbCluster.ResourceTypeNICAccel, GroupKey: fmt.Sprintf("numa%d", node), NUMANode: node, Capacity: count}
}

// memberCPUs returns the nodes_cpus rows and the cpu_shared rows of member.
func memberCPUs(member testMember) ([]dbCluster.CPURow, []dbCluster.InventoryRow) {
	var cpus []dbCluster.CPURow
	shared := make([]dbCluster.InventoryRow, 0, len(member.dedicated))
	overcommit := member.overcommit
	if overcommit == 0 {
		overcommit = 100
	}

	next := int64(0)
	for node := range member.dedicated {
		// Dedicated cores: CPUs next and next+1 share a core. Each cache domain has 4 cores, keyed by its first CPU.
		var domain int64
		for core := range member.dedicated[node] {
			if core%4 == 0 {
				domain = next
			}

			for range 2 {
				cpus = append(cpus, dbCluster.CPURow{CPU: next, Core: next - next%2, CacheDomain: domain, NUMANode: int64(node), Pool: dbCluster.ResourceTypeCPUDedicated})
				next++
			}
		}

		for range member.shared[node] {
			cpus = append(cpus, dbCluster.CPURow{CPU: next, Core: next, CacheDomain: next, NUMANode: int64(node), Pool: dbCluster.ResourceTypeCPUShared})
			next++
		}

		shared = append(shared, dbCluster.InventoryRow{
			ResourceType: dbCluster.ResourceTypeCPUShared,
			GroupKey:     fmt.Sprintf("numa%d", node),
			NUMANode:     int64(node),
			Capacity:     int64(member.shared[node]),
			Overcommit:   overcommit,
		})
	}

	return cpus, shared
}

// seedMembers creates the members in a test cluster, and returns the cluster and the members in order.
func seedMembers(t *testing.T, members []testMember) (*db.Cluster, []db.NodeInfo) {
	t.Helper()

	testCluster, cleanup := db.NewTestCluster(t)
	t.Cleanup(cleanup)

	var infos []db.NodeInfo
	err := testCluster.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		for i, member := range members {
			id, err := tx.CreateNode(member.name, fmt.Sprintf("192.0.2.%d", i+1))
			require.NoError(t, err)

			err = dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, member.devices)
			require.NoError(t, err)

			if len(member.dedicated) > 0 {
				cpus, shared := memberCPUs(member)
				err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, shared)
				require.NoError(t, err)
			}

			infos = append(infos, db.NodeInfo{ID: id, Name: member.name, Address: fmt.Sprintf("192.0.2.%d", i+1), Config: member.config})
		}

		return nil
	})
	require.NoError(t, err)

	return testCluster, infos
}

// names returns the names of members.
func names(members []db.NodeInfo) []string {
	out := make([]string, 0, len(members))
	for _, member := range members {
		out = append(out, member.Name)
	}

	return out
}

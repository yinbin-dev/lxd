package main

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/canonical/lxd/lxd/auth"
	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/warningtype"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/response"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/entity"
)

var clusterCapabilitiesCmd = APIEndpoint{
	Path:        "cluster/capabilities",
	MetricsType: entity.TypeClusterMember,

	Get: APIEndpointAction{Handler: clusterCapabilitiesGet, AccessHandler: allowPermission(entity.TypeServer, auth.EntitlementCanViewResources)},
}

// swagger:operation GET /1.0/cluster/capabilities cluster cluster_capabilities_get
//
//	Get the capability inventory of the cluster members
//
//	Returns, for each cluster member, the GPU, accelerated NIC and shared CPU inventory with its use, and the CPUs
//	of the member with their pool. Requires the capability_placement feature preview.
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    description: API endpoints
//	    schema:
//	      type: object
//	      description: Sync response
//	      properties:
//	        type:
//	          type: string
//	          description: Response type
//	          example: sync
//	        status:
//	          type: string
//	          description: Status description
//	          example: Success
//	        status_code:
//	          type: integer
//	          description: Status code
//	          example: 200
//	        metadata:
//	          type: array
//	          description: The inventory of each member
//	          items:
//	            $ref: "#/definitions/ClusterMemberCapabilities"
//	  "403":
//	    $ref: "#/responses/Forbidden"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func clusterCapabilitiesGet(d *Daemon, r *http.Request) response.Response {
	s := d.State()

	var out []api.ClusterMemberCapabilities
	err := s.DB.Cluster.Transaction(r.Context(), func(ctx context.Context, tx *db.ClusterTx) error {
		members, err := tx.GetNodes(ctx)
		if err != nil {
			return err
		}

		inventory, usage, err := dbCluster.GetClusterResourceInventory(ctx, tx.Tx())
		if err != nil {
			return err
		}

		cpus, err := dbCluster.GetClusterCPUs(ctx, tx.Tx())
		if err != nil {
			return err
		}

		out = make([]api.ClusterMemberCapabilities, 0, len(members))
		for _, member := range members {
			out = append(out, memberCapabilities(member, inventory[member.ID], usage, cpus[member.ID]))
		}

		return nil
	})
	if err != nil {
		return response.SmartError(err)
	}

	return response.SyncResponse(true, out)
}

// memberCapabilities returns the inventory rows of member with their use from usage, and the CPU classification of
// member.
func memberCapabilities(member db.NodeInfo, rows []dbCluster.InventoryRow, usage map[int64]int64, cpus []dbCluster.CPURow) api.ClusterMemberCapabilities {
	capabilities := api.ClusterMemberCapabilities{
		Member:    member.Name,
		Resources: []api.ClusterMemberResource{},
		CPUs:      []api.ClusterMemberCPU{},
	}

	for _, row := range rows {
		capabilities.Resources = append(capabilities.Resources, api.ClusterMemberResource{
			Type:       dbCluster.ResourceTypeName(row.ResourceType),
			GroupKey:   row.GroupKey,
			NUMANode:   row.NUMANode,
			PCIAddress: row.PCIAddress,
			Capacity:   row.Capacity,
			Limit:      row.Limit(),
			Used:       usage[row.ID],
		})
	}

	for _, cpu := range cpus {
		capabilities.CPUs = append(capabilities.CPUs, api.ClusterMemberCPU{
			CPU:         cpu.CPU,
			Core:        cpu.Core,
			L2Domain:    cpu.L2Domain,
			CacheDomain: cpu.CacheDomain,
			NUMANode:    cpu.NUMANode,
			Pool:        dbCluster.ResourceTypeName(cpu.Pool),
			Held:        cpu.InstanceID != nil,
		})
	}

	return capabilities
}

// capabilityMetrics returns the capacity gauges of the local member: the units of each resource type and their
// free part, and the shared CPU capacity and its use on each NUMA node.
func capabilityMetrics(ctx context.Context, tx *db.ClusterTx) (*metrics.MetricSet, error) {
	out := metrics.NewMetricSet(nil)
	nodeID := tx.GetNodeID()

	rows, err := dbCluster.GetNodeResourceInventory(ctx, tx.Tx(), nodeID)
	if err != nil {
		return nil, err
	}

	usage, err := dbCluster.GetNodeResourceUsage(ctx, tx.Tx(), nodeID)
	if err != nil {
		return nil, err
	}

	total := map[string]int64{}
	available := map[string]int64{}
	for _, row := range rows {
		name := dbCluster.ResourceTypeName(row.ResourceType)
		total[name] += row.Limit()
		available[name] += max(0, row.Limit()-usage[row.ID])

		if row.ResourceType == dbCluster.ResourceTypeCPUShared {
			labels := map[string]string{"numa_node": strconv.FormatInt(row.NUMANode, 10)}
			out.AddSamples(metrics.CPUSharedCapacity, metrics.Sample{Labels: labels, Value: float64(row.Limit())})
			out.AddSamples(metrics.CPUSharedAllocated, metrics.Sample{Labels: labels, Value: float64(usage[row.ID])})
		}
	}

	cpus, err := dbCluster.GetNodeCPUs(ctx, tx.Tx(), nodeID)
	if err != nil {
		return nil, err
	}

	for _, cpu := range cpus {
		if cpu.Pool == dbCluster.ResourceTypeCPUShared {
			continue // The cpu_shared inventory rows count the shared pool, with its overcommit.
		}

		name := dbCluster.ResourceTypeName(cpu.Pool)
		total[name]++
		if cpu.Pool == dbCluster.ResourceTypeCPUDedicated && cpu.InstanceID == nil {
			available[name]++
		}
	}

	for _, name := range slices.Sorted(maps.Keys(total)) {
		labels := map[string]string{"resource_type": name}
		out.AddSamples(metrics.CapabilityUnitsTotal, metrics.Sample{Labels: labels, Value: float64(total[name])})
		out.AddSamples(metrics.CapabilityUnitsAvailable, metrics.Sample{Labels: labels, Value: float64(available[name])})
	}

	moveIncomplete, err := moveIncompleteSamples(ctx, tx)
	if err != nil {
		return nil, err
	}

	out.AddSamples(metrics.CapabilityMoveIncomplete, moveIncomplete...)
	return out, nil
}

// moveIncompleteSamples returns a sample with the value 1 for each instance with an unresolved InstanceMoveIncomplete
// on this member, with the project, the name, and the type of the instance as labels.
func moveIncompleteSamples(ctx context.Context, tx *db.ClusterTx) ([]metrics.Sample, error) {
	localName, err := tx.GetLocalNodeName(ctx)
	if err != nil {
		return nil, err
	}

	typeCode := warningtype.InstanceMoveIncomplete
	warnings, err := dbCluster.GetWarnings(ctx, tx.Tx(), dbCluster.WarningFilter{
		Node:     &localName,
		TypeCode: &typeCode,
	})
	if err != nil {
		return nil, err
	}

	samples := []metrics.Sample{}
	for _, warning := range warnings {
		if warning.Status == warningtype.StatusResolved {
			continue
		}

		var name string
		var instanceType instancetype.Type
		err := tx.Tx().QueryRowContext(ctx, "SELECT name, type FROM instances WHERE id = ?", warning.EntityID).Scan(&name, &instanceType)
		if err != nil {
			return nil, err
		}

		samples = append(samples, metrics.Sample{
			Labels: map[string]string{
				"project": warning.Project,
				"name":    name,
				"type":    instanceType.String(),
			},
			Value: 1,
		})
	}

	return samples, nil
}

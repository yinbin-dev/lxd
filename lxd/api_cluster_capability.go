package main

import (
	"context"
	"net/http"

	"github.com/canonical/lxd/lxd/auth"
	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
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

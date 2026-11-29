//go:build linux && cgo && !agent

package cluster

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/canonical/lxd/lxd/db/query"
)

// NodeCount is the part of a shared CPU claim on one NUMA node.
type NodeCount struct {
	NUMANode int64
	Count    int64
}

// DeviceClaim is the unit that one device of an instance holds.
type DeviceClaim struct {
	ResourceType ResourceType
	NUMANode     int64
	GIUUID       string // The group_key of the inventory row, for gpu_mig only.
	InventoryID  int64  // The inventory row of the unit.
}

// InstanceClaim is the claim of one instance on its member.
type InstanceClaim struct {
	DedicatedCPUs   []int64                // The dedicated CPUs that the instance holds.
	DedicatedOnNode map[int64]int64        // The number of dedicated CPUs of the claim on each NUMA node.
	SharedCPUs      []NodeCount            // The shared CPU capacity that the instance holds on each NUMA node.
	Devices         map[string]DeviceClaim // The units of the devices, by device name.
}

// IsEmpty reports whether the instance holds nothing.
func (c InstanceClaim) IsEmpty() bool {
	return len(c.DedicatedCPUs) == 0 && len(c.SharedCPUs) == 0 && len(c.Devices) == 0
}

// N returns the NUMA node of the accelerator that comes first: in the device family with the lowest value, the node
// with the most CPUs of the claim. A tie goes to the lower node. It returns false when the claim has no accelerator.
func (c InstanceClaim) N() (int64, bool) {
	cpusOn := func(node int64) int64 {
		count := c.DedicatedOnNode[node]
		for _, shared := range c.SharedCPUs {
			if shared.NUMANode == node {
				count += shared.Count
			}
		}

		return count
	}

	var first DeviceFamily
	best := int64(-1)
	for _, device := range c.Devices {
		family, ok := FamilyOf(device.ResourceType)
		switch {
		case !ok || (best >= 0 && family > first):
			continue
		case best < 0 || family < first || cpusOn(device.NUMANode) > cpusOn(best) || (cpusOn(device.NUMANode) == cpusOn(best) && device.NUMANode < best):
			first = family
			best = device.NUMANode
		}
	}

	if best < 0 {
		return 0, false
	}

	return best, true
}

// GetNodeInstanceClaims returns the claims of the instances on member nodeID, by instance ID. An instance without a
// claim has no entry.
func GetNodeInstanceClaims(ctx context.Context, tx *sql.Tx, nodeID int64) (map[int64]InstanceClaim, error) {
	return getInstanceClaims(ctx, tx, nodeID, nil)
}

// getInstanceClaims returns the claims of the instances on member nodeID, by instance ID, or only the claim of
// instance instanceID when it is not nil.
func getInstanceClaims(ctx context.Context, tx *sql.Tx, nodeID int64, instanceID *int64) (map[int64]InstanceClaim, error) {
	dedicatedFilter, usageFilter := "", ""
	dedicatedArgs, usageArgs := []any{nodeID}, []any{nodeID}
	if instanceID != nil {
		dedicatedFilter, usageFilter = " AND instance_id = ?", " AND u.instance_id = ?"
		dedicatedArgs = append(dedicatedArgs, *instanceID)
		usageArgs = append(usageArgs, *instanceID)
	}

	claims := map[int64]InstanceClaim{}
	claimOf := func(instanceID int64) InstanceClaim {
		claim, ok := claims[instanceID]
		if !ok {
			claim = InstanceClaim{Devices: map[string]DeviceClaim{}}
		}

		return claim
	}

	err := query.Scan(ctx, tx, `
SELECT instance_id, cpu, numa_node FROM nodes_cpus WHERE node_id = ? AND instance_id IS NOT NULL`+dedicatedFilter+` ORDER BY instance_id, cpu`,
		func(scan func(dest ...any) error) error {
			var instanceID, cpu, numaNode int64
			err := scan(&instanceID, &cpu, &numaNode)
			if err != nil {
				return err
			}

			claim := claimOf(instanceID)
			claim.DedicatedCPUs = append(claim.DedicatedCPUs, cpu)
			if claim.DedicatedOnNode == nil {
				claim.DedicatedOnNode = map[int64]int64{}
			}

			claim.DedicatedOnNode[numaNode]++
			claims[instanceID] = claim
			return nil
		}, dedicatedArgs...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the dedicated CPU claims of member %d: %w", nodeID, err)
	}

	err = query.Scan(ctx, tx, `
SELECT u.instance_id, u.device, u.quantity, inv.resource_type_id, inv.numa_node, inv.group_key, inv.id
  FROM instance_resource_usage u
  JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
 WHERE inv.node_id = ?`+usageFilter+`
 ORDER BY u.instance_id, inv.numa_node`, func(scan func(dest ...any) error) error {
		var instanceID, quantity, numaNode, inventoryID int64
		var device, groupKey string
		var resourceType ResourceType
		err := scan(&instanceID, &device, &quantity, &resourceType, &numaNode, &groupKey, &inventoryID)
		if err != nil {
			return err
		}

		claim := claimOf(instanceID)
		if resourceType == ResourceTypeCPUShared {
			claim.SharedCPUs = append(claim.SharedCPUs, NodeCount{NUMANode: numaNode, Count: quantity})
		} else {
			deviceClaim := DeviceClaim{ResourceType: resourceType, NUMANode: numaNode, InventoryID: inventoryID}
			if resourceType == ResourceTypeGPUMIG {
				deviceClaim.GIUUID = groupKey
			}

			claim.Devices[device] = deviceClaim
		}

		claims[instanceID] = claim
		return nil
	}, usageArgs...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the claims of member %d: %w", nodeID, err)
	}

	// N comes first in SharedCPUs, so that guest NUMA node 0 of a VM is on the node of the accelerator. The other
	// nodes follow in node order.
	for id, claim := range claims {
		n, ok := claim.N()
		slices.SortStableFunc(claim.SharedCPUs, func(a NodeCount, b NodeCount) int {
			if ok && (a.NUMANode == n) != (b.NUMANode == n) {
				if a.NUMANode == n {
					return -1
				}

				return 1
			}

			return cmp.Compare(a.NUMANode, b.NUMANode)
		})

		claims[id] = claim
	}

	return claims, nil
}

// GetInstanceClaim returns the claim of instanceID on member nodeID. It returns an empty claim when the instance
// holds nothing there.
func GetInstanceClaim(ctx context.Context, tx *sql.Tx, nodeID int64, instanceID int64) (InstanceClaim, error) {
	claims, err := getInstanceClaims(ctx, tx, nodeID, &instanceID)
	if err != nil {
		return InstanceClaim{}, err
	}

	claim, ok := claims[instanceID]
	if !ok {
		return InstanceClaim{Devices: map[string]DeviceClaim{}}, nil
	}

	return claim, nil
}

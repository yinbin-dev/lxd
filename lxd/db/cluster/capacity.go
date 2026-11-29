//go:build linux && cgo && !agent

package cluster

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/canonical/lxd/lxd/db/query"
)

// DeviceUnits is an inventory row of a GPU or NIC resource type with the units that instances hold.
type DeviceUnits struct {
	InventoryRow
	Used int64

	// Vendor and Product come from the attributes of the row. They are empty for nic_accel.
	Vendor  string
	Product string
}

// Free returns the units of the row that placement can still give out.
func (d DeviceUnits) Free() int64 {
	return max(0, d.Limit()-d.Used)
}

// FreeCPU is a free dedicated CPU of a member.
type FreeCPU struct {
	CPU         int64
	Core        int64
	L2Domain    int64
	CacheDomain int64
	NUMANode    int64
}

// SharedNode is the shared CPU capacity of one NUMA node of a member.
type SharedNode struct {
	InventoryID int64
	NUMANode    int64
	Limit       int64
	Used        int64
}

// Headroom returns the shared CPU capacity that the node can still give out.
func (s SharedNode) Headroom() int64 {
	return max(0, s.Limit-s.Used)
}

// MemberCapacity is the free capacity of one member, as placement reads it in one transaction.
type MemberCapacity struct {
	NodeID int64

	// Devices are the GPU and NIC inventory rows with their use.
	Devices []DeviceUnits

	// Classified is false when the member has no nodes_cpus rows.
	Classified bool

	// DedicatedFree are the free dedicated CPUs, by NUMA node, L3 domain, L2 domain, core, and CPU.
	DedicatedFree []FreeCPU

	// DedicatedTotal is the number of dedicated CPUs of the member, free and held.
	DedicatedTotal int64

	// Shared is the shared CPU capacity of each NUMA node, by NUMA node.
	Shared []SharedNode

	// CPUPools gives the pool of each CPU, and CPUHeld tells if an instance holds a dedicated CPU.
	CPUPools map[int64]ResourceType
	CPUHeld  map[int64]bool
	CPUNode  map[int64]int64

	// NodeLoad is the number of instances that hold a CPU claim on each NUMA node.
	NodeLoad map[int64]int64
}

// deviceAttributes is the part of the attributes document of a GPU row that placement reads.
type deviceAttributes struct {
	Vendor  string `json:"vendor"`
	Product string `json:"product"`
}

// GetMemberCapacity reads the free GPU, NIC, and CPU capacity of member nodeID.
func GetMemberCapacity(ctx context.Context, tx *sql.Tx, nodeID int64) (MemberCapacity, error) {
	capacities, err := GetMembersCapacity(ctx, tx, []int64{nodeID})
	if err != nil {
		return MemberCapacity{}, err
	}

	return capacities[nodeID], nil
}

// GetMembersCapacity reads the free GPU, NIC, and CPU capacity of the members in nodeIDs, by member. It reads all
// members with four queries.
func GetMembersCapacity(ctx context.Context, tx *sql.Tx, nodeIDs []int64) (map[int64]MemberCapacity, error) {
	capacities := make(map[int64]*MemberCapacity, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		capacities[nodeID] = &MemberCapacity{
			NodeID:   nodeID,
			CPUPools: map[int64]ResourceType{},
			CPUHeld:  map[int64]bool{},
			CPUNode:  map[int64]int64{},
			NodeLoad: map[int64]int64{},
		}
	}

	if len(nodeIDs) == 0 {
		return map[int64]MemberCapacity{}, nil
	}

	nodeArgs := idArgs(nodeIDs)
	rows, err := scanInventoryRows(ctx, tx, `
SELECT id, node_id, resource_type_id, group_key, pci_address, mig_gi, mig_ci, numa_node, capacity, overcommit, attributes
  FROM nodes_resource_inventory
 WHERE node_id IN `+query.Params(len(nodeArgs))+`
 ORDER BY resource_type_id, group_key`, nodeArgs...)
	if err != nil {
		return nil, err
	}

	usage, err := getResourceUsage(ctx, tx, nodeArgs)
	if err != nil {
		return nil, err
	}

	for _, row := range rows {
		capacity := capacities[row.NodeID]
		if row.ResourceType == ResourceTypeCPUShared {
			capacity.Shared = append(capacity.Shared, SharedNode{InventoryID: row.ID, NUMANode: row.NUMANode, Limit: row.Limit(), Used: usage[row.ID]})
			continue
		}

		units, err := newDeviceUnits(row, usage[row.ID])
		if err != nil {
			return nil, err
		}

		capacity.Devices = append(capacity.Devices, units)
	}

	cpus := map[int64][]CPURow{}
	err = query.Scan(ctx, tx, `
SELECT node_id, cpu, core, l2_domain, cache_domain, numa_node, resource_type_id, instance_id
  FROM nodes_cpus
 WHERE node_id IN `+query.Params(len(nodeArgs))+`
 ORDER BY node_id, cpu`, func(scan func(dest ...any) error) error {
		var nodeID int64
		var cpu CPURow
		err := scan(&nodeID, &cpu.CPU, &cpu.Core, &cpu.L2Domain, &cpu.CacheDomain, &cpu.NUMANode, &cpu.Pool, &cpu.InstanceID)
		if err != nil {
			return err
		}

		cpus[nodeID] = append(cpus[nodeID], cpu)
		return nil
	}, nodeArgs...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the CPUs of the members: %w", err)
	}

	for nodeID, capacity := range capacities {
		slices.SortFunc(capacity.Shared, func(a SharedNode, b SharedNode) int { return int(a.NUMANode - b.NUMANode) })
		capacity.setCPUs(cpus[nodeID])
	}

	// The load of a NUMA node is the number of instances that hold a CPU claim on it.
	err = query.Scan(ctx, tx, `
SELECT node_id, numa_node, COUNT(DISTINCT instance_id) FROM (
    SELECT node_id, numa_node, instance_id FROM nodes_cpus WHERE node_id IN `+query.Params(len(nodeArgs))+` AND instance_id IS NOT NULL
    UNION ALL
    SELECT inv.node_id, inv.numa_node, u.instance_id FROM instance_resource_usage u
      JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
     WHERE inv.node_id IN `+query.Params(len(nodeArgs))+` AND inv.resource_type_id = ?)
 GROUP BY node_id, numa_node`, func(scan func(dest ...any) error) error {
		var nodeID, node, count int64
		err := scan(&nodeID, &node, &count)
		if err != nil {
			return err
		}

		capacities[nodeID].NodeLoad[node] = count
		return nil
	}, append(append(slices.Clone(nodeArgs), nodeArgs...), ResourceTypeCPUShared)...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the NUMA node load of the members: %w", err)
	}

	out := make(map[int64]MemberCapacity, len(capacities))
	for nodeID, capacity := range capacities {
		out[nodeID] = *capacity
	}

	return out, nil
}

// setCPUs sets the CPU part of the capacity from the nodes_cpus rows of the member, by CPU number.
func (c *MemberCapacity) setCPUs(cpus []CPURow) {
	c.Classified = len(cpus) > 0
	for _, cpu := range cpus {
		c.CPUPools[cpu.CPU] = cpu.Pool
		c.CPUHeld[cpu.CPU] = cpu.InstanceID != nil
		c.CPUNode[cpu.CPU] = cpu.NUMANode
		if cpu.Pool == ResourceTypeCPUDedicated {
			c.DedicatedTotal++
		}
	}

	for _, cpu := range cpus {
		if cpu.Pool == ResourceTypeCPUDedicated && cpu.InstanceID == nil {
			c.DedicatedFree = append(c.DedicatedFree, FreeCPU{
				CPU:         cpu.CPU,
				Core:        cpu.Core,
				L2Domain:    cpu.L2Domain,
				CacheDomain: cpu.CacheDomain,
				NUMANode:    cpu.NUMANode,
			})
		}
	}

	slices.SortFunc(c.DedicatedFree, func(a FreeCPU, b FreeCPU) int {
		for _, d := range []int64{a.NUMANode - b.NUMANode, a.CacheDomain - b.CacheDomain, a.L2Domain - b.L2Domain, a.Core - b.Core, a.CPU - b.CPU} {
			if d != 0 {
				return int(d)
			}
		}

		return 0
	})
}

// newDeviceUnits returns the units of the GPU or NIC inventory row with used units in use, with the vendor and the
// product from its attributes.
func newDeviceUnits(row InventoryRow, used int64) (DeviceUnits, error) {
	units := DeviceUnits{InventoryRow: row, Used: used}
	if row.Attributes == "" {
		return units, nil
	}

	var attributes deviceAttributes
	err := json.Unmarshal([]byte(row.Attributes), &attributes)
	if err != nil {
		return DeviceUnits{}, fmt.Errorf("Failed parsing the attributes of inventory row %d: %w", row.ID, err)
	}

	units.Vendor = attributes.Vendor
	units.Product = attributes.Product
	return units, nil
}

// idArgs returns ids as query arguments.
func idArgs(ids []int64) []any {
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}

	return args
}

// getResourceUsage returns, for each inventory row of the members in nodeArgs, the sum of the quantities of its usage
// rows. A row without usage has no entry.
func getResourceUsage(ctx context.Context, tx *sql.Tx, nodeArgs []any) (map[int64]int64, error) {
	usage := map[int64]int64{}
	err := query.Scan(ctx, tx, `
SELECT u.node_resource_inventory_id, SUM(u.quantity)
  FROM instance_resource_usage u
  JOIN nodes_resource_inventory inv ON inv.id = u.node_resource_inventory_id
 WHERE inv.node_id IN `+query.Params(len(nodeArgs))+`
 GROUP BY u.node_resource_inventory_id`, func(scan func(dest ...any) error) error {
		var id, quantity int64
		err := scan(&id, &quantity)
		if err != nil {
			return err
		}

		usage[id] = quantity
		return nil
	}, nodeArgs...)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the resource usage of the members: %w", err)
	}

	return usage, nil
}

// GetClusterDeviceUnits returns the GPU and NIC inventory rows of the members in nodeIDs, with their use, in the order
// of nodeIDs. It reads all members with one query for the rows and one for their use.
func GetClusterDeviceUnits(ctx context.Context, tx *sql.Tx, nodeIDs []int64) ([]DeviceUnits, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}

	nodeArgs := idArgs(nodeIDs)
	typeArgs := make([]any, 0, len(deviceResourceTypes))
	for _, resourceType := range deviceResourceTypes {
		typeArgs = append(typeArgs, resourceType)
	}

	rows, err := scanInventoryRows(ctx, tx, `
SELECT id, node_id, resource_type_id, group_key, pci_address, mig_gi, mig_ci, numa_node, capacity, overcommit, attributes
  FROM nodes_resource_inventory
 WHERE node_id IN `+query.Params(len(nodeArgs))+` AND resource_type_id IN `+query.Params(len(typeArgs))+`
 ORDER BY resource_type_id, group_key`, append(nodeArgs, typeArgs...)...)
	if err != nil {
		return nil, err
	}

	usage, err := getResourceUsage(ctx, tx, nodeArgs)
	if err != nil {
		return nil, err
	}

	byNode := map[int64][]InventoryRow{}
	for _, row := range rows {
		byNode[row.NodeID] = append(byNode[row.NodeID], row)
	}

	var out []DeviceUnits
	for _, nodeID := range nodeIDs {
		for _, row := range byNode[nodeID] {
			units, err := newDeviceUnits(row, usage[row.ID])
			if err != nil {
				return nil, err
			}

			out = append(out, units)
		}
	}

	return out, nil
}

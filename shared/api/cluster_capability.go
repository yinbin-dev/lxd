package api

// ClusterMemberCapabilities is the hardware inventory of one cluster member, as capability placement sees it.
//
// swagger:model
//
// API extension: cluster_member_capabilities.
type ClusterMemberCapabilities struct {
	// Name of the cluster member
	// Example: server01
	Member string `json:"member" yaml:"member"`

	// GPU, accelerated NIC and shared CPU inventory of the member
	Resources []ClusterMemberResource `json:"resources" yaml:"resources"`

	// CPUs of the member with their pool. Empty when the member has no CPU classification.
	CPUs []ClusterMemberCPU `json:"cpus" yaml:"cpus"`
}

// ClusterMemberResource is one group of interchangeable units of a cluster member.
//
// swagger:model
//
// API extension: cluster_member_capabilities.
type ClusterMemberResource struct {
	// Resource type: gpu_mig, gpu_physical, gpu_sriov, nic_accel or cpu_shared
	// Example: gpu_physical
	Type string `json:"type" yaml:"type"`

	// Key of the group: a MIG device UUID, "<vendor>:<product>@numa<N>" or "numa<N>"
	// Example: 10de:2331@numa0
	GroupKey string `json:"group_key" yaml:"group_key"`

	// NUMA node of the units
	// Example: 0
	NUMANode int64 `json:"numa_node" yaml:"numa_node"`

	// PCI address of the parent GPU of a MIG device
	// Example: 0000:01:00.0
	PCIAddress string `json:"pci_address,omitempty" yaml:"pci_address,omitempty"`

	// Number of units before overcommit
	// Example: 2
	Capacity int64 `json:"capacity" yaml:"capacity"`

	// Number of units that placement can give out: capacity × overcommit / 100, rounded down
	// Example: 2
	Limit int64 `json:"limit" yaml:"limit"`

	// Number of units that instances hold
	// Example: 1
	Used int64 `json:"used" yaml:"used"`
}

// ClusterMemberCPU is one CPU of a cluster member.
//
// swagger:model
//
// API extension: cluster_member_capabilities.
type ClusterMemberCPU struct {
	// CPU number that Linux gives the CPU
	// Example: 164
	CPU int64 `json:"cpu" yaml:"cpu"`

	// Lowest CPU number of the physical core of the CPU
	// Example: 164
	Core int64 `json:"core" yaml:"core"`

	// Lowest CPU number of the CPUs that share the L2 cache of the CPU on its NUMA node
	// Example: 164
	L2Domain int64 `json:"l2_domain" yaml:"l2_domain"`

	// Lowest CPU number of the CPUs that share the last-level cache of the CPU on its NUMA node
	// Example: 156
	CacheDomain int64 `json:"cache_domain" yaml:"cache_domain"`

	// NUMA node of the CPU
	// Example: 1
	NUMANode int64 `json:"numa_node" yaml:"numa_node"`

	// Pool of the CPU: cpu_dedicated, cpu_shared, cpu_reserved or cpu_excluded
	// Example: cpu_dedicated
	Pool string `json:"pool" yaml:"pool"`

	// Whether an instance holds the CPU. Only a dedicated CPU can have a holder.
	// Example: false
	Held bool `json:"held" yaml:"held"`
}

// Package inventory gives the inventory rows of the CPUs and devices of a host for capability-based placement.
package inventory

import (
	"slices"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/shared/api"
)

// Host is the device resources of the host that the sources read.
type Host struct {
	GPU     *api.ResourcesGPU
	Network *api.ResourcesNetwork
}

// Source gives the inventory rows of one device family from the resources of the host.
type Source interface {
	Rows(host Host) ([]dbCluster.InventoryRow, error)
}

// Rows returns the inventory rows that sources give for host, by resource type and group key.
func Rows(host Host, sources []Source) ([]dbCluster.InventoryRow, error) {
	var rows []dbCluster.InventoryRow
	for _, source := range sources {
		sourceRows, err := source.Rows(host)
		if err != nil {
			return nil, err
		}

		rows = append(rows, sourceRows...)
	}

	slices.SortFunc(rows, func(a dbCluster.InventoryRow, b dbCluster.InventoryRow) int {
		if a.ResourceType != b.ResourceType {
			return int(a.ResourceType - b.ResourceType)
		}

		if a.GroupKey < b.GroupKey {
			return -1
		}

		if a.GroupKey > b.GroupKey {
			return 1
		}

		return 0
	})

	return rows, nil
}

package main

import (
	"context"
	"fmt"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/device/cdi"
	"github.com/canonical/lxd/lxd/placement/inventory"
	"github.com/canonical/lxd/lxd/resources"
	"github.com/canonical/lxd/lxd/state"
)

// inventorySources are the sources of the device inventory of the member.
var inventorySources = []inventory.Source{
	inventory.GPUSource{ListMIG: cdi.ListMIGDevices},
	inventory.NICSource{},
}

// discoverResourceInventory writes the GPU and NIC inventory of the local member to the cluster database.
func discoverResourceInventory(ctx context.Context, s *state.State) error {
	gpus, err := resources.GetGPU()
	if err != nil {
		return fmt.Errorf("Failed reading the GPUs: %w", err)
	}

	network, err := resources.GetNetwork()
	if err != nil {
		return fmt.Errorf("Failed reading the network cards: %w", err)
	}

	host := inventory.Host{
		GPU:     gpus,
		Network: network,
	}

	rows, err := inventory.Rows(host, inventorySources)
	if err != nil {
		return err
	}

	return s.DB.Cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		return dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), tx.GetNodeID(), rows)
	})
}

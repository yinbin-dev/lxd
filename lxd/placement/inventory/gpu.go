package inventory

import (
	"encoding/json"
	"errors"
	"fmt"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/device/cdi"
	"github.com/canonical/lxd/shared/logger"
)

// nvidiaVendorID is the PCI vendor ID of the GPUs that can have MIG mode.
const nvidiaVendorID = "10de"

// MIGLister returns whether the GPU at a PCI address is in MIG mode, and its MIG devices.
type MIGLister func(pciAddress string) (enabled bool, devices []cdi.MIGDevice, err error)

// gpuGroupKey identifies a group of interchangeable GPUs or GPU VFs on one NUMA node.
type gpuGroupKey struct {
	vendorID  string
	productID string
	numaNode  uint64
}

// groupKey returns the group_key of the inventory row of the group.
func (k gpuGroupKey) groupKey() string {
	return fmt.Sprintf("%s:%s@numa%d", k.vendorID, k.productID, k.numaNode)
}

// gpuCard is one GPU of a grouped inventory row, as recorded in its attributes.
type gpuCard struct {
	PCI string `json:"pci"`
	VFs uint64 `json:"vfs,omitempty"`
}

// gpuAttributes is the attributes document of a GPU inventory row.
type gpuAttributes struct {
	Vendor  string    `json:"vendor"`
	Product string    `json:"product"`
	Cards   []gpuCard `json:"cards,omitempty"`
}

// GPUCards returns the PCI addresses of the GPUs of a gpu_physical or gpu_sriov inventory row, from its attributes.
func GPUCards(attributes string) ([]string, error) {
	var parsed gpuAttributes
	err := json.Unmarshal([]byte(attributes), &parsed)
	if err != nil {
		return nil, fmt.Errorf("Failed parsing the GPU inventory attributes: %w", err)
	}

	cards := make([]string, 0, len(parsed.Cards))
	for _, card := range parsed.Cards {
		cards = append(cards, card.PCI)
	}

	return cards, nil
}

// GPUSource gives the gpu_mig, gpu_sriov and gpu_physical rows of the GPUs of the host.
type GPUSource struct {
	// ListMIG lists the MIG devices of a GPU.
	ListMIG MIGLister

	// StoredMIG are the gpu_mig rows of the member in the database.
	StoredMIG []dbCluster.InventoryRow
}

// Rows returns the GPU inventory rows of host. Each GPU gets exactly one resource type: gpu_mig in MIG mode,
// gpu_sriov with VFs enabled, or gpu_physical. A GPU whose MIG devices ListMIG cannot list keeps its StoredMIG rows. A
// GPU without such rows then gets gpu_sriov or gpu_physical.
func (g GPUSource) Rows(host Host) ([]dbCluster.InventoryRow, error) {
	if host.GPU == nil {
		return nil, nil
	}

	if g.ListMIG == nil {
		return nil, errors.New("Missing MIG device lister")
	}

	var rows []dbCluster.InventoryRow
	physical := map[gpuGroupKey][]gpuCard{}
	sriov := map[gpuGroupKey][]gpuCard{}

	for _, card := range host.GPU.Cards {
		key := gpuGroupKey{vendorID: card.VendorID, productID: card.ProductID, numaNode: card.NUMANode}

		// A GPU that is bound to vfio-pci has no NVIDIA driver to list MIG devices, and serves as a whole GPU.
		if card.VendorID == nvidiaVendorID && card.PCIAddress != "" && card.Driver != "vfio-pci" {
			enabled, devices, err := g.ListMIG(card.PCIAddress)
			if err != nil {
				// One GPU that the driver cannot read does not stop the inventory of the other devices.
				logger.Warn("Failed listing the MIG devices of a GPU", logger.Ctx{"pci": card.PCIAddress, "err": err})
				stored := g.storedMIGRows(card.PCIAddress)
				if len(stored) > 0 {
					rows = append(rows, stored...)
					continue
				}
			}

			if err == nil && enabled {
				attributes, err := json.Marshal(gpuAttributes{Vendor: card.VendorID, Product: card.ProductID})
				if err != nil {
					return nil, err
				}

				for _, device := range devices {
					gi := int64(device.GI)
					ci := int64(device.CI)
					rows = append(rows, dbCluster.InventoryRow{
						ResourceType: dbCluster.ResourceTypeGPUMIG,
						GroupKey:     device.UUID,
						PCIAddress:   card.PCIAddress,
						MIGGI:        &gi,
						MIGCI:        &ci,
						NUMANode:     int64(card.NUMANode),
						Capacity:     1,
						Attributes:   string(attributes),
					})
				}

				continue
			}
		}

		if card.SRIOV != nil && card.SRIOV.CurrentVFs > 0 {
			sriov[key] = append(sriov[key], gpuCard{PCI: card.PCIAddress, VFs: card.SRIOV.CurrentVFs})
			continue
		}

		physical[key] = append(physical[key], gpuCard{PCI: card.PCIAddress})
	}

	for resourceType, groups := range map[dbCluster.ResourceType]map[gpuGroupKey][]gpuCard{
		dbCluster.ResourceTypeGPUPhysical: physical,
		dbCluster.ResourceTypeGPUSRIOV:    sriov,
	} {
		for key, cards := range groups {
			capacity := int64(len(cards))
			if resourceType == dbCluster.ResourceTypeGPUSRIOV {
				capacity = 0
				for _, card := range cards {
					capacity += int64(card.VFs)
				}
			}

			attributes, err := json.Marshal(gpuAttributes{Vendor: key.vendorID, Product: key.productID, Cards: cards})
			if err != nil {
				return nil, err
			}

			rows = append(rows, dbCluster.InventoryRow{
				ResourceType: resourceType,
				GroupKey:     key.groupKey(),
				NUMANode:     int64(key.numaNode),
				Capacity:     capacity,
				Attributes:   string(attributes),
			})
		}
	}

	return rows, nil
}

// storedMIGRows returns the StoredMIG rows of the GPU at pciAddress.
func (g GPUSource) storedMIGRows(pciAddress string) []dbCluster.InventoryRow {
	var rows []dbCluster.InventoryRow
	for _, row := range g.StoredMIG {
		if row.ResourceType == dbCluster.ResourceTypeGPUMIG && row.PCIAddress == pciAddress {
			rows = append(rows, row)
		}
	}

	return rows
}

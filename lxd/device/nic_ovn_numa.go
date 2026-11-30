package device

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/canonical/lxd/lxd/network"
)

// sysClassNetPath is the sysfs directory of the network interfaces.
var sysClassNetPath = "/sys/class/net"

// pfNUMANode returns the NUMA node of the network interface name from sysfs. A missing file or a negative value
// gives node 0, the same as the inventory of nic_accel.
func pfNUMANode(name string) (int64, error) {
	path := filepath.Join(sysClassNetPath, name, "device", "numa_node")
	content, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}

		return 0, fmt.Errorf("Failed reading %q: %w", path, err)
	}

	node, err := strconv.ParseInt(strings.TrimSpace(string(content)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("Failed parsing %q: %w", path, err)
	}

	return max(node, 0), nil
}

// pfCandidatesOnNode returns the PFs of pfs on NUMA node node, in their order. numaNode returns the node of a PF.
func pfCandidatesOnNode(pfs []network.PFSwitchDevPort, node int64, numaNode func(name string) (int64, error)) ([]network.PFSwitchDevPort, error) {
	onNode := make([]network.PFSwitchDevPort, 0, len(pfs))
	for _, pf := range pfs {
		pfNode, err := numaNode(pf.Name)
		if err != nil {
			return nil, err
		}

		if pfNode == node {
			onNode = append(onNode, pf)
		}
	}

	return onNode, nil
}

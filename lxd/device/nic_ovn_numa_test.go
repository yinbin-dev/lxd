package device

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/network"
)

func TestPFCandidatesOnNode(t *testing.T) {
	p0 := network.PFSwitchDevPort{Name: "p0", SwitchID: "s0", PFID: 0}
	p1 := network.PFSwitchDevPort{Name: "p1", SwitchID: "s0", PFID: 1}
	p2 := network.PFSwitchDevPort{Name: "p2", SwitchID: "s1", PFID: 0}
	nodes := map[string]int64{"p0": 0, "p1": 1, "p2": 1}
	numaNode := func(name string) (int64, error) {
		node, ok := nodes[name]
		if !ok {
			return 0, errors.New("Unknown PF")
		}

		return node, nil
	}

	tests := []struct {
		name    string
		pfs     []network.PFSwitchDevPort
		node    int64
		want    []network.PFSwitchDevPort
		wantErr bool
	}{
		{name: "Keeps the PFs on the node, in their order", pfs: []network.PFSwitchDevPort{p2, p0, p1}, node: 1, want: []network.PFSwitchDevPort{p2, p1}},
		{name: "Keeps the only PF on the node", pfs: []network.PFSwitchDevPort{p0, p1, p2}, node: 0, want: []network.PFSwitchDevPort{p0}},
		{name: "No PF on the node", pfs: []network.PFSwitchDevPort{p1, p2}, node: 0, want: []network.PFSwitchDevPort{}},
		{name: "No PFs", pfs: nil, node: 0, want: []network.PFSwitchDevPort{}},
		{name: "Error reading the node of a PF", pfs: []network.PFSwitchDevPort{p0, {Name: "p9"}}, node: 0, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pfCandidatesOnNode(tt.pfs, tt.node, numaNode)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPFNUMANode(t *testing.T) {
	root := t.TempDir()
	oldPath := sysClassNetPath
	sysClassNetPath = root
	t.Cleanup(func() { sysClassNetPath = oldPath })

	write := func(name string, content string) {
		dir := filepath.Join(root, name, "device")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "numa_node"), []byte(content), 0o644))
	}

	write("p0", "1\n")
	write("p1", "-1\n")
	write("p2", "bad\n")

	tests := []struct {
		name    string
		pf      string
		want    int64
		wantErr bool
	}{
		{name: "Node from sysfs", pf: "p0", want: 1},
		{name: "No affinity gives node 0", pf: "p1", want: 0},
		{name: "No numa_node file gives node 0", pf: "p3", want: 0},
		{name: "Value that is not a number", pf: "p2", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pfNUMANode(tt.pf)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

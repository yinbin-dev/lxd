package resources

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadNUMANode(t *testing.T) {
	tests := []struct {
		name      string
		content   string // Content of the numa_node file. Empty for no file.
		wantNode  uint64
		wantKnown bool
		wantErr   bool
	}{
		{
			name: "no file",
		},
		{
			name:      "node 0",
			content:   "0\n",
			wantKnown: true,
		},
		{
			name:      "node 1",
			content:   "1\n",
			wantNode:  1,
			wantKnown: true,
		},
		{
			name:    "no affinity",
			content: "-1\n",
		},
		{
			name:    "not a number",
			content: "node\n",
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			devicePath := t.TempDir()
			if test.content != "" {
				writeSysFile(t, devicePath, "numa_node", test.content)
			}

			node, known, err := readNUMANode(devicePath)
			if test.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.wantNode, node)
			assert.Equal(t, test.wantKnown, known)
		})
	}
}

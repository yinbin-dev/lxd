package resources

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPCIDeviceHasNUMANode(t *testing.T) {
	tests := []struct {
		name    string
		content string // Content of the numa_node file. Empty for no file.
		want    bool
		wantErr bool
	}{
		{
			name:    "node 1",
			content: "1\n",
			want:    true,
		},
		{
			name:    "no affinity",
			content: "-1\n",
		},
		{
			name: "no file",
		},
		{
			name:    "not a number",
			content: "node\n",
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			origPci := sysBusPci
			t.Cleanup(func() { sysBusPci = origPci })
			sysBusPci = t.TempDir()

			address := "0000:41:00.0"
			if test.content != "" {
				writeSysFile(t, filepath.Join(sysBusPci, address), "numa_node", test.content)
			}

			got, err := PCIDeviceHasNUMANode(address)
			if test.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

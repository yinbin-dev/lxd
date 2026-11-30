package drivers

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNumaNodeMemory(t *testing.T) {
	tests := []struct {
		name      string
		memSizeMB int64
		vcpus     []int
		pageMB    int64
		want      []int64
	}{
		{name: "Share of the vCPUs", memSizeMB: 12288, vcpus: []int{8, 4}, want: []int64{8192, 4096}},
		{name: "Remainder on the first node", memSizeMB: 1000, vcpus: []int{1, 1, 1}, want: []int64{334, 333, 333}},
		{name: "One node", memSizeMB: 4096, vcpus: []int{3}, want: []int64{4096}},
		{name: "Whole 2 MiB pages", memSizeMB: 1001, vcpus: []int{1, 1, 1}, pageMB: 2, want: []int64{337, 332, 332}},
		{name: "Whole 1 GiB pages", memSizeMB: 12288, vcpus: []int{2, 1}, pageMB: 1024, want: []int64{8192, 4096}},
		{name: "A node without memory", memSizeMB: 2048, vcpus: []int{1, 1}, pageMB: 1024 * 4, want: nil},
		{name: "No node", memSizeMB: 1024, vcpus: nil, want: nil},
		{name: "No vCPU", memSizeMB: 1024, vcpus: []int{0, 0}, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, numaNodeMemory(tt.memSizeMB, tt.vcpus, tt.pageMB))
		})
	}
}

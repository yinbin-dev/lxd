package inventory

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseOvercommitPercentage(t *testing.T) {
	tests := []struct {
		value   string
		want    int64
		wantErr bool
	}{
		{value: "1", want: 100},
		{value: "1.5", want: 150},
		{value: "1.15", want: 115},
		{value: "2.05", want: 205},
		{value: "10", want: 1000},
		{value: "1000", want: 100000},
		{value: "1000.01", wantErr: true},
		{value: "92233720368547758", wantErr: true},
		{value: "0.5", wantErr: true},
		{value: "1.155", wantErr: true},
		{value: "1.", wantErr: true},
		{value: ".5", wantErr: true},
		{value: "-1", wantErr: true},
		{value: "+2", wantErr: true},
		{value: "one", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			got, err := ParseOvercommitPercentage(test.value)
			if test.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestParseCPUPoolConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  map[string]string
		want    CPUPoolConfig
		wantErr bool
	}{
		{
			name:   "defaults",
			config: map[string]string{},
			want:   CPUPoolConfig{dedicatedPercent: 50, overcommit: 100},
		},
		{
			name:   "shared only",
			config: map[string]string{"resources.cpu.shared": "70"},
			want:   CPUPoolConfig{dedicatedPercent: 30, overcommit: 100},
		},
		{
			name: "all keys",
			config: map[string]string{
				"resources.cpu.exclude":           "0,1, 288",
				"resources.cpu.dedicated":         "60",
				"resources.cpu.shared":            "40",
				"resources.cpu.dedicated.reserve": "0",
				"resources.cpu.shared.overcommit": "1.5",
			},
			want: CPUPoolConfig{excluded: []int64{0, 1, 288}, dedicatedPercent: 60, overcommit: 150},
		},
		{
			name:    "sum not 100",
			config:  map[string]string{"resources.cpu.dedicated": "60", "resources.cpu.shared": "60"},
			wantErr: true,
		},
		{
			name:    "fraction",
			config:  map[string]string{"resources.cpu.dedicated": "33.5"},
			wantErr: true,
		},
		{
			name:    "signed percentage",
			config:  map[string]string{"resources.cpu.shared": "+70"},
			wantErr: true,
		},
		{
			name:    "reserve out of range",
			config:  map[string]string{"resources.cpu.dedicated.reserve": "101"},
			wantErr: true,
		},
		{
			name:    "range in exclude",
			config:  map[string]string{"resources.cpu.exclude": "0-3"},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseCPUPoolConfig(test.config)
			if test.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestCoreScheduling(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]string
		pool   string
		want   bool
	}{
		{
			name:   "dedicated default",
			config: map[string]string{},
			pool:   "dedicated",
			want:   true,
		},
		{
			name:   "dedicated off",
			config: map[string]string{"resources.cpu.dedicated.core_scheduling": "false"},
			pool:   "dedicated",
			want:   false,
		},
		{
			name:   "dedicated on",
			config: map[string]string{"resources.cpu.dedicated.core_scheduling": "true"},
			pool:   "dedicated",
			want:   true,
		},
		{
			name:   "shared default",
			config: map[string]string{},
			pool:   "shared",
			want:   false,
		},
		{
			name:   "shared on",
			config: map[string]string{"resources.cpu.shared.core_scheduling": "true"},
			pool:   "shared",
			want:   true,
		},
		{
			name:   "shared off",
			config: map[string]string{"resources.cpu.shared.core_scheduling": "false"},
			pool:   "shared",
			want:   false,
		},
		{
			name:   "shared ignores the dedicated key",
			config: map[string]string{"resources.cpu.dedicated.core_scheduling": "true"},
			pool:   "shared",
			want:   false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, CoreScheduling(test.config, test.pool))
		})
	}
}

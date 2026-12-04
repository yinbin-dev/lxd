package drivers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
	"github.com/canonical/lxd/shared/logger"
)

func TestInstanceEphemeralNetworkForwardAllowed(t *testing.T) {
	cluster, cleanup := db.NewTestCluster(t)
	defer cleanup()

	ctx := context.Background()
	var networkID int64
	var instanceID int
	err := cluster.Transaction(ctx, func(ctx context.Context, tx *db.ClusterTx) error {
		var err error
		networkID, err = tx.CreateNetwork(ctx, api.ProjectDefaultName, "ovn0", "", db.NetworkTypeOVN, nil)
		if err != nil {
			return err
		}

		err = tx.Tx().QueryRowContext(ctx, `
INSERT INTO instances (node_id, name, architecture, type, project_id, description)
VALUES (1, 'c1', 1, 0, 1, '') RETURNING id
`).Scan(&instanceID)
		if err != nil {
			return err
		}

		_, err = tx.CreateNetworkForward(ctx, networkID, false, &api.NetworkForwardsPost{
			ListenAddress: "192.0.2.10",
			NetworkForwardPut: api.NetworkForwardPut{
				Config: map[string]string{"target_instance": "c1", "target_device": "eth1"},
			},
		})
		return err
	})
	require.NoError(t, err)

	d := common{
		id: instanceID, name: "c1", project: api.Project{Name: api.ProjectDefaultName},
		state: &state.State{DB: &db.DB{Cluster: cluster}}, logger: logger.Log, ephemeral: true,
		expandedDevices: deviceConfig.Devices{"root": {"type": "disk", "path": "/", "pool": "default"}},
	}

	for _, action := range []instance.UpdateAction{instance.UpdateActionUser, instance.UpdateActionInternal} {
		err := d.validateConfig(nil, nil, nil, nil, nil, nil, action)
		require.NoError(t, err)
	}
}

func TestDeviceVolatile(t *testing.T) {
	d := &common{
		localConfig: map[string]string{
			"volatile.eth0.hwaddr":           "00:16:3e:00:00:01",
			"volatile.eth0.last_state.mtu":   "1500",
			"volatile.eth0.100.hwaddr":       "00:16:3e:00:00:02",
			"volatile.eth0.100.host_name":    "veth100",
			"volatile.eth0.removed.hwaddr":   "00:16:3e:00:00:03",
			"volatile.eth1.hwaddr":           "00:16:3e:00:00:04",
			"volatile.base_image":            "abc",
			"volatile.eth0.100.last_state.x": "y",
		},
		localDevices: deviceConfig.Devices{
			"eth0": {"type": "nic"},
		},
		expandedDevices: deviceConfig.Devices{
			"eth0":     {"type": "nic"},
			"eth0.100": {"type": "nic"},
			"eth1":     {"type": "nic"},
		},
	}

	// Keys of a device that no longer exists are still attributed to the shorter device name.
	assert.Equal(t, map[string]string{
		"hwaddr":         "00:16:3e:00:00:01",
		"last_state.mtu": "1500",
		"removed.hwaddr": "00:16:3e:00:00:03",
	}, d.deviceVolatile("eth0"))

	assert.Equal(t, map[string]string{
		"hwaddr":       "00:16:3e:00:00:02",
		"host_name":    "veth100",
		"last_state.x": "y",
	}, d.deviceVolatile("eth0.100"))

	assert.Equal(t, map[string]string{"hwaddr": "00:16:3e:00:00:04"}, d.deviceVolatile("eth1"))
	assert.Empty(t, d.deviceVolatile("eth2"))
}

func TestRejectNewDeviceUnit(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	tests := []struct {
		name    string
		devices deviceConfig.Devices
		wantErr string
	}{
		{
			name:    "No device",
			devices: deviceConfig.Devices{},
		},
		{
			name:    "Disk and plain nic",
			devices: deviceConfig.Devices{"root": {"type": "disk"}, "eth0": {"type": "nic", "nictype": "ovn"}},
		},
		{
			name:    "Physical gpu",
			devices: deviceConfig.Devices{"gpu0": {"type": "gpu"}},
			wantErr: `Device "gpu0" cannot be added`,
		},
		{
			name:    "Preferred mig gpu",
			devices: deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "mig", "mig.gi": "1", "mig.ci": "0", "required": "false"}},
			wantErr: `Device "gpu0" cannot be added`,
		},
		{
			name:    "vdpa nic",
			devices: deviceConfig.Devices{"eth1": {"type": "nic", "network": "ovn0", "acceleration": "vdpa"}},
			wantErr: `Device "eth1" cannot be added`,
		},
		{
			name:    "mdev gpu",
			devices: deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "mdev"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &common{dbType: instancetype.Container}
			err := d.rejectNewDeviceUnit(tt.devices)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}

			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestPoolCoreSchedPolicy(t *testing.T) {
	tests := []struct {
		name   string
		pool   string
		config map[string]string
		want   coreSchedPolicy
	}{
		{
			name:   "no pool gets its own cookie",
			pool:   "",
			config: map[string]string{"resources.cpu.dedicated.core_scheduling": "false"},
			want:   coreSchedPolicy{enabled: true},
		},
		{
			name:   "dedicated by default",
			pool:   "dedicated",
			config: map[string]string{},
			want: coreSchedPolicy{
				enabled:    true,
				allThreads: true,
			},
		},
		{
			name:   "dedicated off",
			pool:   "dedicated",
			config: map[string]string{"resources.cpu.dedicated.core_scheduling": "false"},
			want:   coreSchedPolicy{},
		},
		{
			name:   "shared by default",
			pool:   "shared",
			config: map[string]string{},
			want:   coreSchedPolicy{},
		},
		{
			name:   "shared on",
			pool:   "shared",
			config: map[string]string{"resources.cpu.shared.core_scheduling": "true"},
			want: coreSchedPolicy{
				enabled: true,
				project: true,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, poolCoreSchedPolicy(test.pool, test.config))
		})
	}
}

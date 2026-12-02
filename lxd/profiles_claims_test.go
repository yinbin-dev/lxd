package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/metrics"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

// seedProfileClaimMember adds a member with 4 dedicated CPUs and one GPU, and the instance rows 1 and 2 on it.
func seedProfileClaimMember(t *testing.T, ctx context.Context, tx *db.ClusterTx) db.NodeInfo {
	t.Helper()

	id, err := tx.CreateNode("member01", "192.0.2.1")
	require.NoError(t, err)

	err = dbCluster.ReplaceNodeDeviceInventory(ctx, tx.Tx(), id, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeGPUPhysical,
		GroupKey:     "10de:2331@numa0",
		Capacity:     1,
		Attributes:   `{"vendor":"10de","product":"2331"}`,
	}})
	require.NoError(t, err)

	cpus := make([]dbCluster.CPURow, 0, 4)
	for cpu := range int64(4) {
		cpus = append(cpus, dbCluster.CPURow{
			CPU:  cpu,
			Core: cpu - cpu%2,
			Pool: dbCluster.ResourceTypeCPUDedicated,
		})
	}

	err = dbCluster.ReplaceNodeCPUClassification(ctx, tx.Tx(), id, cpus, []dbCluster.InventoryRow{{
		ResourceType: dbCluster.ResourceTypeCPUShared,
		GroupKey:     "numa0",
		Capacity:     0,
		Overcommit:   100,
	}})
	require.NoError(t, err)

	for i := range 2 {
		_, err = tx.Tx().ExecContext(ctx, fmt.Sprintf(`INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (%d, %d, 'c%d', 2, 0, 1, '')`, i+1, id, i+1))
		require.NoError(t, err)
	}

	return db.NodeInfo{
		ID:      id,
		Name:    "member01",
		Address: "192.0.2.1",
	}
}

func TestClaimProfileChange(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	profile := api.Profile{
		Name:    "p1",
		Config:  map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"},
		Devices: map[string]map[string]string{},
	}

	running := map[string]string{"volatile.last_state.power": instance.PowerStateRunning}

	args := func(id int, instanceType instancetype.Type, config map[string]string) db.InstanceArgs {
		return db.InstanceArgs{
			ID:       id,
			Node:     "member01",
			Type:     instanceType,
			Project:  api.ProjectDefaultName,
			Name:     fmt.Sprintf("c%d", id),
			Config:   config,
			Devices:  deviceConfig.Devices{},
			Profiles: []api.Profile{profile},
		}
	}

	tests := []struct {
		name       string
		inst       db.InstanceArgs
		req        api.ProfilePut
		wantStatus int
		wantCPUs   int
		stopped    bool // The instance holds no claim, as after an evacuation that stopped it.
		held       bool // The instance holds its claim with a claim hold, as after a stop.
	}{
		{
			name:     "An instance that an evacuation stopped with a claim hold keeps its CPUs",
			inst:     args(1, instancetype.Container, running),
			req:      api.ProfilePut{Config: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"}},
			held:     true,
			wantCPUs: 2,
		},
		{
			name:     "A stopped instance with a claim hold releases the CPUs that a smaller count drops",
			inst:     args(1, instancetype.Container, map[string]string{}),
			req:      api.ProfilePut{Config: map[string]string{"limits.cpu": "1", "limits.cpu.pool": "dedicated"}},
			held:     true,
			wantCPUs: 1,
		},
		{
			name:     "A stopped instance claims nothing",
			inst:     args(1, instancetype.Container, map[string]string{}),
			req:      api.ProfilePut{Config: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"}},
			wantCPUs: 2,
		},
		{
			name:     "An instance that an evacuation stopped claims nothing",
			inst:     args(1, instancetype.Container, running),
			req:      api.ProfilePut{Config: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"}},
			stopped:  true,
			wantCPUs: 0,
		},
		{
			name:     "A running container claims the added CPUs",
			inst:     args(1, instancetype.Container, running),
			req:      api.ProfilePut{Config: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"}},
			wantCPUs: 4,
		},
		{
			name:       "A running container that the member cannot hold fails",
			inst:       args(1, instancetype.Container, running),
			req:        api.ProfilePut{Config: map[string]string{"limits.cpu": "8", "limits.cpu.pool": "dedicated"}},
			wantStatus: http.StatusConflict,
			wantCPUs:   2,
		},
		{
			name: "A new gpu device on a running instance fails",
			inst: args(1, instancetype.Container, running),
			req: api.ProfilePut{
				Config:  profile.Config,
				Devices: map[string]map[string]string{"gpu0": {"type": "gpu", "gputype": "physical"}},
			},
			wantStatus: http.StatusBadRequest,
			wantCPUs:   2,
		},
		{
			name:       "A pool change of a running VM fails",
			inst:       args(1, instancetype.VM, running),
			req:        api.ProfilePut{Config: map[string]string{"limits.cpu": "2", "limits.cpu.pool": "shared"}},
			wantStatus: http.StatusBadRequest,
			wantCPUs:   2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clusterDB, cleanup := db.NewTestCluster(t)
			defer cleanup()

			var member db.NodeInfo
			err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				member = seedProfileClaimMember(t, ctx, tx)
				err := tx.UpdateInstanceConfig(test.inst.ID, test.inst.Config)
				require.NoError(t, err)

				if test.stopped {
					return nil
				}

				// The instance holds the claim of the current profile.
				requirement, err := placement.DeriveCapabilityRequirement(test.inst.Type, profile.Config, deviceConfig.Devices{})
				require.NoError(t, err)
				_, err = placement.ReconcileClaims(ctx, tx, placement.ReconcileTarget{
					Member:      member,
					InstanceID:  1,
					Requirement: requirement,
				})
				if err != nil || !test.held {
					return err
				}

				return dbCluster.SetInstanceClaimHold(ctx, tx.Tx(), 1, time.Now())
			})
			require.NoError(t, err)

			// The profile transaction rolls back on an error.
			err = clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				return claimProfileChange(ctx, tx, nil, map[int]db.InstanceArgs{test.inst.ID: test.inst}, "p1", test.req)
			})
			if test.wantStatus == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.True(t, api.StatusErrorCheck(err, test.wantStatus), err.Error())
				assert.Contains(t, err.Error(), `Instance "c1"`)
			}

			err = clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
				claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
				require.NoError(t, err)
				assert.Len(t, claim.DedicatedCPUs, test.wantCPUs)
				return nil
			})
			require.NoError(t, err)
		})
	}
}

func TestClaimProfileChangeEvacuatedMember(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	// An evacuation stopped the instance, and its power state stays RUNNING. Its config gives no claim.
	inst := db.InstanceArgs{
		ID:      1,
		Node:    "member01",
		Type:    instancetype.Container,
		Project: api.ProjectDefaultName,
		Name:    "c1",
		Config:  map[string]string{"volatile.last_state.power": instance.PowerStateRunning},
		Devices: deviceConfig.Devices{},
		Profiles: []api.Profile{{
			Name:    "p1",
			Config:  map[string]string{},
			Devices: map[string]map[string]string{},
		}},
	}

	req := api.ProfilePut{
		Config:  map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"},
		Devices: map[string]map[string]string{"gpu0": {"type": "gpu", "gputype": "physical"}},
	}

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		member := seedProfileClaimMember(t, ctx, tx)
		err := tx.UpdateInstanceConfig(inst.ID, inst.Config)
		require.NoError(t, err)

		err = tx.UpdateNodeStatus(member.ID, db.ClusterMemberStateEvacuated)
		require.NoError(t, err)

		// The change applies, and the stopped instance claims nothing.
		err = claimProfileChange(ctx, tx, nil, map[int]db.InstanceArgs{inst.ID: inst}, "p1", req)
		require.NoError(t, err)

		claim, err := dbCluster.GetInstanceClaim(ctx, tx.Tx(), member.ID, 1)
		require.NoError(t, err)
		assert.True(t, claim.IsEmpty())
		return nil
	})
	require.NoError(t, err)
}

func TestClaimProfileChangeKeptClaim(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	profile := api.Profile{
		Name:   "p1",
		Config: map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"},
	}

	running := map[string]string{"volatile.last_state.power": instance.PowerStateRunning}
	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, 1, 'c1', 2, 0, 1, '')`)
		require.NoError(t, err)
		return tx.UpdateInstanceConfig(1, running)
	})
	require.NoError(t, err)

	// The member that the instance names does not exist, so the claim read of the running instance fails.
	inst := db.InstanceArgs{
		ID:       1,
		Node:     "member99",
		Type:     instancetype.Container,
		Project:  api.ProjectDefaultName,
		Name:     "c1",
		Config:   running,
		Devices:  deviceConfig.Devices{},
		Profiles: []api.Profile{profile},
	}

	change := func(config map[string]string) error {
		return clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
			return claimProfileChange(ctx, tx, nil, map[int]db.InstanceArgs{inst.ID: inst}, "p1", api.ProfilePut{Config: config})
		})
	}

	// A change that keeps the capability requirement reads nothing.
	err = change(map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated", "user.foo": "bar"})
	require.NoError(t, err)

	// A change of the CPU count reads the instance.
	err = change(map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"})
	require.Error(t, err)
	assert.True(t, api.StatusErrorCheck(err, http.StatusNotFound), err.Error())
}

func TestProfileChangeKeepsClaim(t *testing.T) {
	profile := api.Profile{
		Name:    "p1",
		Config:  map[string]string{"limits.cpu": "2"},
		Devices: map[string]map[string]string{"gpu0": {"type": "gpu", "gputype": "physical"}},
	}

	tests := []struct {
		name         string
		instanceType instancetype.Type
		req          api.ProfilePut
		want         bool
	}{
		{
			name:         "A key without a capability",
			instanceType: instancetype.Container,
			req: api.ProfilePut{
				Config:  map[string]string{"limits.cpu": "2", "user.foo": "bar"},
				Devices: profile.Devices,
			},
			want: true,
		},
		{
			name:         "A nic without acceleration",
			instanceType: instancetype.Container,
			req: api.ProfilePut{
				Config:  profile.Config,
				Devices: map[string]map[string]string{"gpu0": profile.Devices["gpu0"], "eth0": {"type": "nic", "network": "lxdbr0"}},
			},
			want: true,
		},
		{
			name:         "A new CPU count",
			instanceType: instancetype.Container,
			req: api.ProfilePut{
				Config:  map[string]string{"limits.cpu": "4"},
				Devices: profile.Devices,
			},
		},
		{
			name:         "A removed gpu",
			instanceType: instancetype.Container,
			req: api.ProfilePut{
				Config: profile.Config,
			},
		},
		{
			name:         "A pool key of a VM with the same pool",
			instanceType: instancetype.VM,
			req: api.ProfilePut{
				Config:  map[string]string{"limits.cpu": "2", "limits.cpu.pool": "shared"},
				Devices: profile.Devices,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inst := db.InstanceArgs{
				Type:     test.instanceType,
				Config:   map[string]string{},
				Devices:  deviceConfig.Devices{},
				Profiles: []api.Profile{profile},
			}

			assert.Equal(t, test.want, profileChangeKeepsClaim(nil, inst, "p1", test.req))
		})
	}
}

func TestCheckNewDeviceUnits(t *testing.T) {
	gpu := deviceConfig.Device{"type": "gpu", "gputype": "physical"}
	nic := deviceConfig.Device{"type": "nic", "network": "ovn0"}

	tests := []struct {
		name       string
		oldDevices deviceConfig.Devices
		newDevices deviceConfig.Devices
		wantErr    bool
	}{
		{
			name:       "No change",
			oldDevices: deviceConfig.Devices{"gpu0": gpu},
			newDevices: deviceConfig.Devices{"gpu0": gpu},
		},
		{
			name:       "A removed gpu",
			oldDevices: deviceConfig.Devices{"gpu0": gpu},
			newDevices: deviceConfig.Devices{},
		},
		{
			name:       "A new nic without acceleration",
			oldDevices: deviceConfig.Devices{},
			newDevices: deviceConfig.Devices{"eth0": nic},
		},
		{
			name:       "A new gpu",
			oldDevices: deviceConfig.Devices{},
			newDevices: deviceConfig.Devices{"gpu0": gpu},
			wantErr:    true,
		},
		{
			name:       "A gpu whose requirement changes",
			oldDevices: deviceConfig.Devices{"gpu0": gpu},
			newDevices: deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "physical", "required": "false"}},
			wantErr:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkNewDeviceUnits(instancetype.Container, test.oldDevices, test.newDevices)
			if test.wantErr {
				assert.True(t, api.StatusErrorCheck(err, http.StatusBadRequest))
				return
			}

			assert.NoError(t, err)
		})
	}
}

func TestRecordProfileApplyFailure(t *testing.T) {
	features.EnableForTest(t, features.CapabilityPlacement)

	oldProfile := api.Profile{
		Name:   "p1",
		Config: map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"},
	}

	newProfile := api.Profile{
		Name:   "p1",
		Config: map[string]string{"limits.cpu": "4", "limits.cpu.pool": "dedicated"},
	}

	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		_, err := tx.Tx().ExecContext(ctx, `INSERT INTO instances (id, node_id, name, architecture, type, project_id, description) VALUES (1, 1, 'c1', 2, 0, 1, '')`)
		require.NoError(t, err)

		// The instance holds the 4 CPUs of the new config, and its guest keeps the 2 CPUs of the old config.
		_, err = tx.Tx().ExecContext(ctx, `INSERT INTO nodes_cpus (node_id, cpu, core, l2_domain, cache_domain, numa_node, resource_type_id, instance_id) VALUES (1, 0, 0, 0, 0, 0, ?, 1), (1, 1, 0, 0, 0, 0, ?, 1), (1, 2, 2, 2, 0, 0, ?, 1), (1, 3, 2, 2, 0, 0, ?, 1)`, dbCluster.ResourceTypeCPUDedicated, dbCluster.ResourceTypeCPUDedicated, dbCluster.ResourceTypeCPUDedicated, dbCluster.ResourceTypeCPUDedicated)
		require.NoError(t, err)

		inst := db.InstanceArgs{
			ID:       1,
			Type:     instancetype.Container,
			Project:  api.ProjectDefaultName,
			Name:     "c1",
			Config:   map[string]string{"volatile.last_state.power": instance.PowerStateRunning},
			Profiles: []api.Profile{oldProfile},
		}

		gauge := func() []metrics.Sample {
			var samples []metrics.Sample
			for _, sample := range metrics.CapabilitySamples()[metrics.CapabilityApplyFailedCPUs] {
				if sample.Labels["name"] == "c1" {
					samples = append(samples, sample)
				}
			}

			return samples
		}

		// A change without CPU keys records nothing.
		err = recordProfileApplyFailure(ctx, tx, nil, inst, []api.Profile{oldProfile}, errors.New("Failed"))
		require.NoError(t, err)
		assert.Empty(t, gauge())

		// A stopped instance records nothing.
		stopped := inst
		stopped.Config = map[string]string{}
		err = recordProfileApplyFailure(ctx, tx, nil, stopped, []api.Profile{newProfile}, errors.New("Failed"))
		require.NoError(t, err)
		assert.Empty(t, gauge())

		// A CPU change records the 2 CPUs that the guest does not use.
		err = recordProfileApplyFailure(ctx, tx, nil, inst, []api.Profile{newProfile}, errors.New("Failed updating cpu limit"))
		require.NoError(t, err)
		require.Len(t, gauge(), 1)
		assert.Equal(t, float64(2), gauge()[0].Value)
		return nil
	})
	require.NoError(t, err)
}

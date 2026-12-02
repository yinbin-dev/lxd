package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/operationtype"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
)

func TestMoveTargetSubject(t *testing.T) {
	expandedConfig := map[string]string{"limits.cpu": "2", "limits.cpu.pool": "dedicated"}
	expandedDevices := deviceConfig.Devices{"gpu0": {"type": "gpu", "gputype": "physical"}}

	tests := []struct {
		name        string
		targetArgs  *db.InstanceArgs
		wantPool    string
		wantCount   int64
		wantDevices []string
	}{
		{
			name:        "Without target arguments, the current config applies",
			wantPool:    placement.CPUPoolDedicated,
			wantCount:   2,
			wantDevices: []string{"gpu0"},
		},
		{
			name: "The request config and the profiles of the target project apply",
			targetArgs: &db.InstanceArgs{
				Config:  map[string]string{"limits.cpu": "6"},
				Devices: deviceConfig.Devices{},
				Profiles: []api.Profile{{
					Name:    "default",
					Config:  map[string]string{"limits.cpu": "4", "limits.cpu.pool": "shared"},
					Devices: map[string]map[string]string{},
				}},
			},
			wantPool:  placement.CPUPoolShared,
			wantCount: 6,
		},
		{
			name: "A device of a target profile applies",
			targetArgs: &db.InstanceArgs{
				Config:  map[string]string{},
				Devices: deviceConfig.Devices{},
				Profiles: []api.Profile{{
					Name:    "gpu",
					Config:  map[string]string{},
					Devices: map[string]map[string]string{"gpu1": {"type": "gpu", "gputype": "physical"}},
				}},
			},
			wantDevices: []string{"gpu1"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			subject := moveTargetSubject(instancetype.Container, expandedConfig, expandedDevices, nil, test.targetArgs)
			requirement, err := placement.DeriveCapabilityRequirement(subject.Type, subject.ExpandedConfig, subject.ExpandedDevices)
			require.NoError(t, err)
			assert.Equal(t, test.wantPool, requirement.CPUPool)
			assert.Equal(t, test.wantCount, requirement.CPUCount)

			devices := []string{}
			for _, device := range requirement.Devices {
				devices = append(devices, device.Device)
			}

			assert.ElementsMatch(t, test.wantDevices, devices)
		})
	}
}

func TestMoveClaimTrackerWait(t *testing.T) {
	tracker := &moveClaimTracker{
		ends:  map[int]chan struct{}{},
		moves: map[int]int{},
	}

	// No move of the instance runs on this member.
	assert.NoError(t, tracker.Wait(context.Background(), 41))

	// A wait ends when the move ends.
	end := tracker.Start(42)
	done := make(chan error, 1)
	go func() {
		done <- tracker.Wait(context.Background(), 42)
	}()

	select {
	case err := <-done:
		t.Fatalf("The wait ended before the move: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	end()
	end()
	assert.NoError(t, <-done)
	assert.NoError(t, tracker.Wait(context.Background(), 42))

	// A wait ends with the context.
	end = tracker.Start(43)
	defer end()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, tracker.Wait(ctx, 43), context.Canceled)

	// Two moves of one instance that overlap: the wait ends only when the two moves end.
	first := tracker.Start(44)
	second := tracker.Start(44)
	second()
	assert.ErrorIs(t, tracker.Wait(ctx, 44), context.Canceled)
	first()
	assert.NoError(t, tracker.Wait(ctx, 44))
}

func TestMoveClaimTrackerRecordOpen(t *testing.T) {
	clusterDB, cleanup := db.NewTestCluster(t)
	defer cleanup()

	err := clusterDB.Transaction(context.Background(), func(ctx context.Context, tx *db.ClusterTx) error {
		insert := func(id int, instanceID int, status api.StatusCode) {
			_, err := tx.Tx().ExecContext(ctx, `
INSERT INTO operations (id, uuid, node_id, type, project_id, class, metadata, inputs, error, conflict_reference, status_code)
VALUES (?, ?, 1, ?, 1, ?, '', '', '', ?, ?)`, id, fmt.Sprintf("op-%d", id), operationtype.InstanceMoveClaim, operationtype.OperationClassDurable, moveClaimConflictReference(instanceID), status)
			require.NoError(t, err)
		}

		insert(1, 7, api.Running)
		insert(2, 8, api.Success)

		// A running record is open, and a finished record or no record is not.
		for instanceID, want := range map[int]bool{7: true, 8: false, 9: false} {
			open, err := moveClaims.RecordOpen(ctx, tx, instanceID)
			require.NoError(t, err)
			assert.Equal(t, want, open, "instance %d", instanceID)
		}

		return nil
	})
	require.NoError(t, err)
}

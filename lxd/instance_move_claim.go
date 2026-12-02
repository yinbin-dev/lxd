package main

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/db/operationtype"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/operations"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/lxd/state"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/entity"
)

// durableOperationInputKeyMoveClaimInstanceID is the input of an InstanceMoveClaim record that holds the ID of the
// instance.
const durableOperationInputKeyMoveClaimInstanceID operations.InputKey = "instance_id"

func init() {
	operations.RegisterDurableOperationRunHook(operationtype.InstanceMoveClaim, instanceMoveClaimRunHook)
}

// moveClaimConflictReference returns the conflict reference of the InstanceMoveClaim record of instance instanceID.
// It uses the ID, because a move can rename the instance.
func moveClaimConflictReference(instanceID int) string {
	return fmt.Sprintf("instance_move_claim/%d", instanceID)
}

// moveClaimTracker knows the moves that own the claims of their instances: the moves of this member that run, and
// the InstanceMoveClaim records that are not finished.
type moveClaimTracker struct {
	mu sync.Mutex

	// ends holds a channel for the moves of each instance on this member that have a move claim record, by instance
	// ID. The channel closes when the last of these moves ends.
	ends map[int]chan struct{}

	// moves holds the number of moves of each instance in ends.
	moves map[int]int
}

// moveClaims is the move claim tracker of this member.
var moveClaims = &moveClaimTracker{
	ends:  map[int]chan struct{}{},
	moves: map[int]int{},
}

// Start registers the move of instance instanceID on this member, and returns the function that ends it. The function
// can run more than one time. Moves of one instance that overlap share one channel in ends.
func (t *moveClaimTracker) Start(instanceID int) func() {
	t.mu.Lock()
	end, ok := t.ends[instanceID]
	if !ok {
		end = make(chan struct{})
		t.ends[instanceID] = end
	}

	t.moves[instanceID]++
	t.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()

			t.moves[instanceID]--
			if t.moves[instanceID] > 0 {
				return
			}

			delete(t.moves, instanceID)
			delete(t.ends, instanceID)
			close(end)
		})
	}
}

// Wait returns when the move of instance instanceID on this member ends, or at once when this member runs no such
// move. It returns the error of ctx when ctx ends first.
func (t *moveClaimTracker) Wait(ctx context.Context, instanceID int) error {
	t.mu.Lock()
	end, ok := t.ends[instanceID]
	t.mu.Unlock()
	if !ok {
		return nil
	}

	select {
	case <-end:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecordOpen reports in tx whether the InstanceMoveClaim record of instance instanceID is not finished. While it is
// not finished, the move owns the claims of the instance.
func (t *moveClaimTracker) RecordOpen(ctx context.Context, tx *db.ClusterTx, instanceID int) (bool, error) {
	_, err := dbCluster.GetRunningOperationByConflictReference(ctx, tx.Tx(), moveClaimConflictReference(instanceID))
	if err == nil {
		return true, nil
	}

	if api.StatusErrorCheck(err, http.StatusNotFound) {
		return false, nil
	}

	return false, err
}

// instanceMoveClaimRunHook finishes an InstanceMoveClaim record when the move of its instance on this member ends.
// After a daemon restart, or on the leader after a takeover, no move of the instance runs on the member of the hook,
// so the record finishes at once.
func instanceMoveClaimRunHook(ctx context.Context, op *operations.Operation) error {
	instanceID, err := operations.GetOperationInputValue[int](op, durableOperationInputKeyMoveClaimInstanceID)
	if err != nil {
		return err
	}

	return moveClaims.Wait(ctx, instanceID)
}

// moveTargetRequirement returns the capability requirement of an instance after a move. targetArgs are the target
// arguments of the move, which carry the changes of the request and the profiles of the target project. Without
// target arguments, the instance keeps its expanded config and devices.
func moveTargetRequirement(instanceType instancetype.Type, expandedConfig map[string]string, expandedDevices deviceConfig.Devices, globalConfig map[string]string, targetArgs *db.InstanceArgs) (*placement.CapabilityRequirement, error) {
	if targetArgs == nil {
		return placement.DeriveCapabilityRequirement(instanceType, expandedConfig, expandedDevices)
	}

	targetConfig := instancetype.ExpandInstanceConfig(globalConfig, targetArgs.Config, targetArgs.Profiles)
	targetDevices := instancetype.ExpandInstanceDevices(targetArgs.Devices.Clone(), targetArgs.Profiles)
	return placement.DeriveCapabilityRequirement(instanceType, targetConfig, targetDevices)
}

// scheduleMoveClaim writes an InstanceMoveClaim record for the move of the running instance inst from member source
// to member target, and the claim of capability on target, in one transaction. The record finishes when the function
// that moveClaims.Start returned for the instance runs. It returns the operation of the record. It fails when the instance
// still holds the claims of an earlier move on a member other than source, or when a different record of the instance is
// not finished.
func scheduleMoveClaim(s *state.State, inst instance.Instance, source db.NodeInfo, target db.NodeInfo, capability *placement.CapabilityRequirement) (*operations.Operation, error) {
	instanceURL := entity.InstanceURL(inst.Project().Name, inst.Name())
	args := operations.OperationArgs{
		ProjectName:       inst.Project().Name,
		EntityURL:         instanceURL,
		Type:              operationtype.InstanceMoveClaim,
		Class:             operationtype.OperationClassDurable,
		ConflictReference: moveClaimConflictReference(inst.ID()),
		Precondition: func(ctx context.Context, tx *db.ClusterTx) error {
			nodes, err := dbCluster.GetInstanceClaimNodesOffNode(ctx, tx.Tx(), int64(inst.ID()), source.ID)
			if err != nil {
				return err
			}

			if len(nodes) > 0 {
				member, err := tx.GetNodeByID(ctx, nodes[0])
				if err != nil {
					return err
				}

				return api.StatusErrorf(http.StatusConflict, "Instance %q holds a claim from an earlier move on member %q, try again later", inst.Name(), member.Name)
			}

			return instancePostClaimTarget(ctx, tx, inst, target, capability)
		},
	}

	err := args.SetInputValues(map[operations.InputKey]any{
		durableOperationInputKeyMoveClaimInstanceID: inst.ID(),
	})
	if err != nil {
		return nil, err
	}

	return operations.ScheduleServerOperation(s, args)
}

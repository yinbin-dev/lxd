package main

import (
	"context"
	"sync"

	"github.com/canonical/lxd/lxd/db"
	"github.com/canonical/lxd/lxd/db/operationtype"
	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/operations"
	"github.com/canonical/lxd/lxd/placement"
)

// durableOperationInputKeyMoveClaimInstanceID is the input of an InstanceMoveClaim record that holds the ID of the
// instance.
const durableOperationInputKeyMoveClaimInstanceID operations.InputKey = "instance_id"

func init() {
	operations.RegisterDurableOperationRunHook(operationtype.InstanceMoveClaim, instanceMoveClaimRunHook)
}

// moveClaimTracker knows the moves of this member that own the claims of their instances.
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

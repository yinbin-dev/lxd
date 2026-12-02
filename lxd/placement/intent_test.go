package placement

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/lxd/instance/instancetype"
)

func TestIntentPolicies(t *testing.T) {
	tests := []struct {
		intent Intent
		policy intentPolicy
	}{
		{
			intent: IntentStart,
		},
		{
			intent: IntentCreate,
		},
		{
			intent: IntentMove,
		},
		{
			intent: IntentRunningUpdate,
			policy: intentPolicy{
				running: true,
			},
		},
		{
			intent: IntentProfileChange,
			policy: intentPolicy{
				running:   true,
				keepsHeld: true,
			},
		},
	}

	assert.Len(t, intentPolicies, len(tests))
	for _, test := range tests {
		assert.Equal(t, test.policy, test.intent.policy(), "intent %d", test.intent)
	}

	vm := ReconcileTarget{
		Type:   instancetype.VM,
		Intent: IntentRunningUpdate,
	}

	assert.True(t, vm.runningVM())
	vm.Intent = IntentStart
	assert.False(t, vm.runningVM())
	container := ReconcileTarget{
		Type:   instancetype.Container,
		Intent: IntentRunningUpdate,
	}

	assert.False(t, container.runningVM())
}

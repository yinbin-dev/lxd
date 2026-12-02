package placement

// Intent is the event that makes the claim of an instance agree with its config.
type Intent int

const (
	// IntentStart is a start of the instance. The claim keeps the held units that still fit.
	IntentStart Intent = iota

	// IntentCreate is a new instance row. The instance holds no unit yet.
	IntentCreate

	// IntentMove is the claim on the target member of a move. The instance holds no unit on that member yet.
	IntentMove

	// IntentRunningUpdate is a config change of a running instance, or a running instance at daemon startup. The CPU
	// claim of a running VM cannot move to a different pool, and a CPU increase cannot add a NUMA node.
	IntentRunningUpdate

	// IntentProfileChange is a profile change of a running instance. The claim gets the units that the change adds,
	// and keeps the units that it drops. The guest can use the dropped units until it applies the new config, and a
	// later IntentRunningUpdate releases them.
	IntentProfileChange
)

// intentPolicy is how one Intent changes the claim of an instance.
type intentPolicy struct {
	// running is true when the instance runs during the change. The CPU claim of a running VM keeps its pool, and a
	// CPU increase keeps the NUMA nodes of the instance.
	running bool

	// keepsHeld is true when the claim keeps each unit that it holds. The guest can use a dropped unit until it
	// applies the new config.
	keepsHeld bool
}

// intentPolicies is the policy of each Intent.
var intentPolicies = map[Intent]intentPolicy{
	IntentStart:  {},
	IntentCreate: {},
	IntentMove:   {},
	IntentRunningUpdate: {
		running: true,
	},
	IntentProfileChange: {
		running:   true,
		keepsHeld: true,
	},
}

// policy returns the policy of the intent.
func (i Intent) policy() intentPolicy {
	return intentPolicies[i]
}

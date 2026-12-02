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

	// IntentStoppedUpdate is a config change or a profile change of a stopped instance that holds a claim. The claim
	// releases the units that the change drops, and gets no new unit. The next start claims the added units.
	IntentStoppedUpdate
)

// intentPolicy is how one Intent changes the claim of an instance.
type intentPolicy struct {
	// running is true when the instance runs during the change. The CPU claim of a running VM keeps its pool, and a
	// CPU increase keeps the NUMA nodes of the instance.
	running bool

	// keepsHeld is true when the claim keeps each unit that it holds. The guest can use a dropped unit until it
	// applies the new config.
	keepsHeld bool

	// skipsAdded is true when the claim gets no unit that the change adds. The next start claims the added units.
	skipsAdded bool

	// noUnitIsFine is true when a member without a free CPU leaves the CPU claim released.
	noUnitIsFine bool

	// decidesAgain is true when each preferred device gets a new try. The volatile.<name>.unmet keys of an earlier
	// run do not count.
	decidesAgain bool

	// writesUnmet is true when the changes to the volatile.<name>.unmet keys go to the instance row.
	writesUnmet bool
}

// intentPolicies is the policy of each Intent.
var intentPolicies = map[Intent]intentPolicy{
	IntentStart: {
		decidesAgain: true,
		writesUnmet:  true,
	},
	IntentCreate: {
		decidesAgain: true,
		writesUnmet:  true,
	},
	IntentMove: {
		decidesAgain: true,
	},
	IntentRunningUpdate: {
		running:     true,
		writesUnmet: true,
	},
	IntentProfileChange: {
		running:     true,
		keepsHeld:   true,
		writesUnmet: true,
	},
	IntentStoppedUpdate: {
		skipsAdded:   true,
		noUnitIsFine: true,
		writesUnmet:  true,
	},
}

// policy returns the policy of the intent.
func (i Intent) policy() intentPolicy {
	return intentPolicies[i]
}

// DecidesAgain reports whether each preferred device gets a new try, so that the volatile.<name>.unmet keys of an
// earlier run do not count.
func (i Intent) DecidesAgain() bool {
	return i.policy().decidesAgain
}

// WritesUnmet reports whether the changes to the volatile.<name>.unmet keys go to the instance row.
func (i Intent) WritesUnmet() bool {
	return i.policy().writesUnmet
}

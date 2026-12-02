package placement

import (
	"time"

	"github.com/canonical/lxd/shared"
)

// HoldPolicy is the claim hold of stopped instances that instances.placement.claim.expiry sets.
type HoldPolicy struct {
	value string
}

// NewHoldPolicy returns the hold policy of value, the value of instances.placement.claim.expiry.
func NewHoldPolicy(value string) HoldPolicy {
	return HoldPolicy{value: value}
}

// expiresAt returns the time at which a hold that started at heldSince expires. It returns false when the policy
// turns the hold off: 0, a period of zero, or a value that is not valid.
func (p HoldPolicy) expiresAt(heldSince time.Time) (time.Time, bool) {
	if p.value == "" || p.value == "0" {
		return time.Time{}, false
	}

	expiry, err := shared.GetExpiry(heldSince, p.value)
	if err != nil || !expiry.After(heldSince) {
		return time.Time{}, false
	}

	return expiry, true
}

// On reports whether the policy keeps the claim of a stopped instance.
func (p HoldPolicy) On() bool {
	_, ok := p.expiresAt(time.Now())
	return ok
}

// Expired reports whether a hold that started at heldSince expired at now. A policy that turns the hold off expires
// each hold.
func (p HoldPolicy) Expired(heldSince time.Time, now time.Time) bool {
	expiry, ok := p.expiresAt(heldSince)
	return !ok || !expiry.After(now)
}

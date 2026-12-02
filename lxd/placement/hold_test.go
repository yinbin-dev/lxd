package placement

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestHoldPolicy(t *testing.T) {
	since := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		value  string
		expiry time.Time
		on     bool
	}{
		{value: "24H", expiry: since.Add(24 * time.Hour), on: true},
		{value: "30M", expiry: since.Add(30 * time.Minute), on: true},
		{value: "1d 12H", expiry: since.Add(36 * time.Hour), on: true},
		{value: "0"},
		{value: "0M"},
		{value: ""},
		{value: "forever"},
	}

	for _, test := range tests {
		policy := NewHoldPolicy(test.value)
		expiry, ok := policy.expiresAt(since)
		assert.Equal(t, test.on, ok, test.value)
		assert.True(t, test.expiry.Equal(expiry), test.value)
		assert.Equal(t, test.on, policy.On(), test.value)

		// A hold expires at its expiry, and a policy that turns the hold off expires each hold.
		assert.Equal(t, !test.on, policy.Expired(since, since), test.value)
		if test.on {
			assert.False(t, policy.Expired(since, test.expiry.Add(-time.Second)), test.value)
			assert.True(t, policy.Expired(since, test.expiry), test.value)
		}
	}
}

func TestHoldPolicyDue(t *testing.T) {
	now := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	holds := map[int64]time.Time{
		1: now.Add(-25 * time.Hour),
		2: now.Add(-time.Hour),
		3: now.Add(-48 * time.Hour),
		4: now.Add(-24 * time.Hour),
	}

	// The expired holds, oldest first. A hold that expires at now is due.
	assert.Equal(t, []int64{3, 1, 4}, NewHoldPolicy("24H").Due(holds, now))

	// A value that turns the hold off expires each hold.
	assert.Equal(t, []int64{3, 1, 4, 2}, NewHoldPolicy("0").Due(holds, now))
}

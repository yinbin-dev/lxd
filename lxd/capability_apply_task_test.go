package main

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
)

func TestCapabilityApplyDue(t *testing.T) {
	last := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		count int
		after time.Duration
		want  bool
	}{
		{name: "The first retry is due after 1 minute", count: 1, after: time.Minute, want: true},
		{name: "The first retry is not due before 1 minute", count: 1, after: 59 * time.Second, want: false},
		{name: "The third retry waits 4 minutes", count: 3, after: 3 * time.Minute, want: false},
		{name: "The third retry is due after 4 minutes", count: 3, after: 4 * time.Minute, want: true},
		{name: "The fifth retry is due after 16 minutes", count: 5, after: 16 * time.Minute, want: true},
		{name: "No retry follows the sixth attempt", count: 6, after: 24 * time.Hour, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			warning := dbCluster.Warning{
				Count:        test.count,
				LastSeenDate: last,
			}

			assert.Equal(t, test.want, capabilityApplyDue(warning, last.Add(test.after)))
		})
	}
}

func TestOldestCapabilityApplies(t *testing.T) {
	first := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	warnings := []dbCluster.Warning{
		{ID: 1, FirstSeenDate: first.Add(2 * time.Minute)},
		{ID: 2, FirstSeenDate: first},
		{ID: 3, FirstSeenDate: first.Add(time.Minute)},
	}

	sorted := oldestCapabilityApplies(warnings)
	ids := make([]int, 0, len(sorted))
	for _, warning := range sorted {
		ids = append(ids, warning.ID)
	}

	assert.Equal(t, []int{2, 3, 1}, ids)
	assert.Equal(t, 1, warnings[0].ID)
}

// fakeLiveCPUs is a liveCPUInstance whose apply waits for delay, and returns err.
type fakeLiveCPUs struct {
	delay time.Duration
	err   error
}

// ApplyLiveCPUs waits for the delay of f, and returns its error.
func (f fakeLiveCPUs) ApplyLiveCPUs() error {
	time.Sleep(f.delay)
	return f.err
}

func TestApplyLiveCPUsWithTimeout(t *testing.T) {
	released := make(chan struct{}, 1)
	release := func() { released <- struct{}{} }

	timedOut, err := applyLiveCPUsWithTimeout(fakeLiveCPUs{}, time.Second, release)
	assert.False(t, timedOut)
	assert.NoError(t, err)

	timedOut, err = applyLiveCPUsWithTimeout(fakeLiveCPUs{err: errors.New("Failed updating cpu limit")}, time.Second, release)
	assert.False(t, timedOut)
	assert.EqualError(t, err, "Failed updating cpu limit")
	assert.Empty(t, released)

	// An apply that does not return in time runs release when it returns.
	timedOut, err = applyLiveCPUsWithTimeout(fakeLiveCPUs{delay: 50 * time.Millisecond}, 10*time.Millisecond, release)
	assert.True(t, timedOut)
	assert.EqualError(t, err, "Timed out applying the CPUs of the guest")

	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("The late apply did not run release")
	}
}

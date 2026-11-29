package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement"
)

func TestInstancesPostRecordUnmet(t *testing.T) {
	config := map[string]string{"limits.cpu": "2"}
	plan := &placement.ClaimPlan{Unmet: map[string]placement.UnmetPreference{
		"gpu0": {ResourceType: dbCluster.ResourceTypeGPUPhysical, Reason: "capacity"},
		"":     {ResourceType: dbCluster.ResourceTypeCPUDedicated, Reason: "reserve"},
	}}

	got := instancesPostRecordUnmet(config, plan)
	assert.Equal(t, map[string]string{"limits.cpu": "2", "volatile.gpu0.unmet": "true"}, got)
	assert.Equal(t, map[string]string{"limits.cpu": "2"}, config)
	assert.Equal(t, config, instancesPostRecordUnmet(config, nil))
}

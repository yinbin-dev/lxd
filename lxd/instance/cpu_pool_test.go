package instance

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/lxd/instance/instancetype"
)

func TestValidConfigCPUPoolWithCpuset(t *testing.T) {
	// A cpuset with a dedicated or prefer_dedicated pool is rejected. The check does not depend on the key validator,
	// so it runs on an expanded config of type Any.
	for _, pool := range []string{"dedicated", "prefer_dedicated"} {
		err := ValidConfig(nil, map[string]string{"limits.cpu": "0-3", "limits.cpu.pool": pool}, true, instancetype.Any)
		assert.Error(t, err, pool)
	}

	err := ValidConfig(nil, map[string]string{"limits.cpu": "0-3"}, true, instancetype.Any)
	assert.NoError(t, err)
}

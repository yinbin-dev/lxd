package instancetype

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/shared/features"
)

func TestDefaultVMCPULimit(t *testing.T) {
	assert.Equal(t, "1", DefaultVMCPULimit())

	features.EnableForTest(t, features.CapabilityPlacement)
	assert.Equal(t, "2", DefaultVMCPULimit())
}

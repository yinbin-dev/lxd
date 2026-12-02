package config

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/canonical/lxd/shared/features"
)

func TestCapabilityReserveValidator(t *testing.T) {
	if features.IsEnabled(features.CapabilityPlacement) {
		assert.NoError(t, capabilityReserveValidator("0"))
		assert.NoError(t, capabilityReserveValidator("100"))
		assert.Error(t, capabilityReserveValidator("101"))
		assert.Error(t, capabilityReserveValidator("half"))
		return
	}

	assert.NoError(t, capabilityReserveValidator(""))
	assert.NoError(t, capabilityReserveValidator("50"))
	assert.Error(t, capabilityReserveValidator("60"))
}

func TestClaimExpiryValidator(t *testing.T) {
	if features.IsEnabled(features.CapabilityPlacement) {
		assert.NoError(t, claimExpiryValidator("0"))
		assert.NoError(t, claimExpiryValidator("30M"))
		assert.NoError(t, claimExpiryValidator("1d 12H"))
		assert.Error(t, claimExpiryValidator("24"))
		assert.Error(t, claimExpiryValidator("forever"))
		return
	}

	assert.NoError(t, claimExpiryValidator(""))
	assert.NoError(t, claimExpiryValidator("24H"))
	assert.Error(t, claimExpiryValidator("1H"))
}

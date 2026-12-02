package instance

import (
	"errors"
	"net/http"
	"strings"

	deviceConfig "github.com/canonical/lxd/lxd/device/config"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/lxd/placement"
	"github.com/canonical/lxd/shared/api"
)

// ClaimSubject is the config of an instance that InstanceClaims.Reconcile makes its claim agree with.
type ClaimSubject struct {
	// Type is the type of the instance.
	Type instancetype.Type

	// ExpandedConfig is the expanded config that the claim follows.
	ExpandedConfig map[string]string

	// ExpandedDevices are the expanded devices that the claim follows.
	ExpandedDevices deviceConfig.Devices

	// LocalConfig is the local config of the instance, for its volatile.<name>.unmet keys.
	LocalConfig map[string]string
}

// claimError gives err the HTTP status of the failure of a claim: a conflict when the member cannot supply a required
// unit, and a bad request for a change that a running instance cannot apply.
func claimError(err error) error {
	switch {
	case errors.Is(err, placement.ErrNoEligibleCandidate):
		return api.StatusErrorf(http.StatusConflict, "%w", err)
	case errors.Is(err, placement.ErrRunningVMPoolChange), errors.Is(err, placement.ErrCPUsOnNewNUMANode):
		return api.StatusErrorf(http.StatusBadRequest, "%w", err)
	}

	return err
}

// isUnmetKey reports whether key is a volatile.<name>.unmet key.
func isUnmetKey(key string) bool {
	return strings.HasPrefix(key, "volatile.") && strings.HasSuffix(key, ".unmet")
}

// withoutUnmetKeys returns a copy of config without its volatile.<name>.unmet keys.
func withoutUnmetKeys(config map[string]string) map[string]string {
	out := make(map[string]string, len(config))
	for key, value := range config {
		if !isUnmetKey(key) {
			out[key] = value
		}
	}

	return out
}

// withStaleUnmetKeysCleared returns changes with a removal of each volatile.<name>.unmet key of config that changes
// does not set again.
func withStaleUnmetKeysCleared(config map[string]string, changes map[string]string) map[string]string {
	for key := range config {
		if !isUnmetKey(key) || changes[key] == "true" {
			continue
		}

		if changes == nil {
			changes = map[string]string{}
		}

		changes[key] = ""
	}

	return changes
}

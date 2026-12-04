package inventory

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared"
)

// CPUPoolConfig is the CPU pool configuration of a cluster member, from its resources.cpu.* keys.
type CPUPoolConfig struct {
	excluded         []int64 // The CPUs that LXD does not use.
	dedicatedPercent int64   // The target percentage of the remaining CPUs for the dedicated pool.
	overcommit       int64   // The overcommit of the shared pool, as a whole percentage. 100 is no overcommit.
}

// maxOvercommitPercentage is the largest overcommit of the shared pool, as a whole percentage.
const maxOvercommitPercentage = 100000

// ParseOvercommitPercentage returns value, a decimal with a maximum of two decimal places, as a whole percentage.
// The value must be from 1 to 1000.
func ParseOvercommitPercentage(value string) (int64, error) {
	whole, fraction, hasFraction := strings.Cut(value, ".")
	if whole == "" || (hasFraction && (fraction == "" || len(fraction) > 2)) {
		return 0, fmt.Errorf("Invalid overcommit %q: use a decimal with a maximum of two decimal places", value)
	}

	for len(fraction) < 2 {
		fraction += "0"
	}

	percentage, err := strconv.ParseInt(whole+fraction, 10, 64)
	if err != nil || strings.ContainsAny(value, "+-") {
		return 0, fmt.Errorf("Invalid overcommit %q: use a decimal with a maximum of two decimal places", value)
	}

	if percentage < 100 {
		return 0, fmt.Errorf("Invalid overcommit %q: the minimum is 1", value)
	}

	if percentage > maxOvercommitPercentage {
		return 0, fmt.Errorf("Invalid overcommit %q: the maximum is %d", value, maxOvercommitPercentage/100)
	}

	return percentage, nil
}

// parsePercentage returns value as a whole number from 0 to 100.
func parsePercentage(value string) (int64, error) {
	percentage, err := strconv.ParseInt(value, 10, 64)
	if err != nil || strings.ContainsAny(value, "+-") || percentage < 0 || percentage > 100 {
		return 0, fmt.Errorf("Invalid percentage %q: use a whole number from 0 to 100", value)
	}

	return percentage, nil
}

// ParseCPUPoolConfig returns the CPU pool configuration in the member config. It applies the defaults to the keys
// that have no value.
func ParseCPUPoolConfig(config map[string]string) (CPUPoolConfig, error) {
	pools := CPUPoolConfig{dedicatedPercent: 50, overcommit: 100}

	if config["resources.cpu.exclude"] != "" {
		for _, field := range strings.Split(config["resources.cpu.exclude"], ",") {
			cpu, err := strconv.ParseUint(strings.TrimSpace(field), 10, 32)
			if err != nil {
				return CPUPoolConfig{}, fmt.Errorf("Invalid CPU %q in \"resources.cpu.exclude\": use a comma-separated list of CPU IDs", field)
			}

			pools.excluded = append(pools.excluded, int64(cpu))
		}
	}

	dedicated, hasDedicated := config["resources.cpu.dedicated"]
	shared, hasShared := config["resources.cpu.shared"]
	if hasDedicated && dedicated != "" {
		percentage, err := parsePercentage(dedicated)
		if err != nil {
			return CPUPoolConfig{}, fmt.Errorf("Invalid \"resources.cpu.dedicated\": %w", err)
		}

		pools.dedicatedPercent = percentage
	}

	if hasShared && shared != "" {
		percentage, err := parsePercentage(shared)
		if err != nil {
			return CPUPoolConfig{}, fmt.Errorf("Invalid \"resources.cpu.shared\": %w", err)
		}

		if dedicated != "" && pools.dedicatedPercent+percentage != 100 {
			return CPUPoolConfig{}, errors.New(`The sum of "resources.cpu.dedicated" and "resources.cpu.shared" must be 100`)
		}

		pools.dedicatedPercent = 100 - percentage
	}

	if config["resources.cpu.dedicated.reserve"] != "" {
		_, err := parsePercentage(config["resources.cpu.dedicated.reserve"])
		if err != nil {
			return CPUPoolConfig{}, fmt.Errorf("Invalid \"resources.cpu.dedicated.reserve\": %w", err)
		}
	}

	if config["resources.cpu.shared.overcommit"] != "" {
		percentage, err := ParseOvercommitPercentage(config["resources.cpu.shared.overcommit"])
		if err != nil {
			return CPUPoolConfig{}, fmt.Errorf("Invalid \"resources.cpu.shared.overcommit\": %w", err)
		}

		pools.overcommit = percentage
	}

	return pools, nil
}

// CoreScheduling returns whether the member config turns on core scheduling for the instances in the CPU pool named
// pool. Core scheduling is on by default in the dedicated pool, and off by default in the shared pool.
func CoreScheduling(config map[string]string, pool string) bool {
	value := config["resources.cpu."+pool+".core_scheduling"]
	if pool == models.CPUPoolDedicated {
		return shared.IsTrueOrEmpty(value)
	}

	return shared.IsTrue(value)
}

package placement

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	clusterConfig "github.com/canonical/lxd/lxd/cluster/config"
	"github.com/canonical/lxd/lxd/db"
	dbCluster "github.com/canonical/lxd/lxd/db/cluster"
	"github.com/canonical/lxd/lxd/placement/internal/engine"
	"github.com/canonical/lxd/lxd/placement/internal/filters"
	"github.com/canonical/lxd/lxd/placement/internal/models"
	"github.com/canonical/lxd/shared/api"
	"github.com/canonical/lxd/shared/features"
)

// ErrNoEligibleCandidate marks the error that PlaceInstance returns when a stage legitimately leaves
// no candidate cluster member. The error wraps the stage error, which carries the reason.
var ErrNoEligibleCandidate = errors.New("No eligible candidate cluster member")

// Request holds the inputs of one placement decision.
type Request struct {
	// Candidates are the cluster members to choose from.
	Candidates []db.NodeInfo

	// PlacementGroup is the group the instance belongs to, or nil.
	PlacementGroup *api.PlacementGroup

	// ClusterGroupName restricts the candidates to a cluster group when no placement group applies.
	ClusterGroupName string

	// ExcludedFailureDomains is the cluster-wide instances.placement.failure_domain.exclude list.
	ExcludedFailureDomains []string

	// Project is the project of the instance. Its limits.placement.hosts.max applies while the
	// failure_domain_placement preview is on.
	Project api.Project

	// Evacuation excludes the instances of the local member from the placement group accounting,
	// because they are about to leave it.
	Evacuation bool

	// MovingID is the ID of an instance that moves away from its member, or 0. It does not count
	// toward the footprint of its project.
	MovingID int64

	// Capability is the capability requirement of the instance, or nil. It applies only while the
	// capability_placement preview is on.
	Capability *CapabilityRequirement
}

// CapabilityRequirement is the capability that the devices and limits of an instance make necessary.
type CapabilityRequirement = models.CapabilityRequirement

// ClaimPlan holds the units that placement selected on one member.
type ClaimPlan = models.ClaimPlan

// UnmetPreference is a preference that a claim plan does not supply.
type UnmetPreference = models.UnmetPreference

// CPUPool is one pool of the CPUs of a member that a claim takes from.
type CPUPool = models.CPUPool

// PoolOf returns the pool of claim: dedicated when it holds a dedicated CPU, else shared when it holds shared
// capacity. It returns nil for a claim without CPUs.
func PoolOf(claim dbCluster.InstanceClaim) CPUPool {
	return models.PoolOf(claim)
}

// CPUSlot is one CPU that PickCPUs can take, with its domains in the cache hierarchy of its NUMA node.
type CPUSlot = models.CPUSlot

// PickCPUs returns count CPUs of slots, the available CPUs of one NUMA node, from as few domains as possible at each
// cache level, the outer level first. With leastLoad, two equal domains go in the order of the load of the CPUs that
// the pick takes, else in the order of their available CPUs (best fit).
func PickCPUs(slots []CPUSlot, count int, leastLoad bool) []int64 {
	return models.PickCPUs(slots, count, leastLoad)
}

// CPUsOf returns the CPUs of claim in the two pools: its dedicated CPUs and its shared capacity.
func CPUsOf(claim dbCluster.InstanceClaim) int64 {
	return models.CPUsOf(claim)
}

// CPU pools that PoolOf returns.
const (
	CPUPoolShared    = models.CPUPoolShared
	CPUPoolDedicated = models.CPUPoolDedicated
)

// capabilityStage removes the candidates that cannot supply the capability requirement.
var capabilityStage = engine.Stage{
	Label:     "capabilities",
	Condition: filters.HasCapabilityRequirement,
	Filter:    filters.FilterByCapabilities,
}

// claimStage selects the member and the units of the capability claim. It is the last stage.
var claimStage = engine.Stage{
	Label:     "capability claim",
	Condition: filters.HasCapabilityRequirement,
	Filter:    filters.ClaimCapability,
}

// projectMemberLimitStage applies limits.placement.hosts.max of the project.
var projectMemberLimitStage = engine.Stage{
	Label:     "project member limit",
	Condition: filters.HasProjectMemberLimit,
	Filter:    filters.FilterByProjectFootprint,
}

// newPlacementArgs converts req into the arguments of the placement stages.
func newPlacementArgs(ctx context.Context, tx *db.ClusterTx, req Request) (*models.PlacementArgs, error) {
	args := &models.PlacementArgs{
		PlacementGroup:         req.PlacementGroup,
		ClusterGroupName:       req.ClusterGroupName,
		ExcludedFailureDomains: req.ExcludedFailureDomains,
		ProjectName:            req.Project.Name,
		Evacuation:             req.Evacuation,
		MovingID:               req.MovingID,
	}

	// The project limit exists only while the failure_domain_placement preview is on.
	raw := ""
	if features.IsEnabled(features.FailureDomainPlacement) {
		raw = req.Project.Config["limits.placement.hosts.max"]
	}

	if raw != "" {
		maxHosts, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("Invalid value for \"limits.placement.hosts.max\": %w", err)
		}

		args.ProjectMaxHosts = maxHosts
	}

	if req.Capability != nil && features.IsEnabled(features.CapabilityPlacement) {
		config, err := clusterConfig.Load(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("Failed loading the cluster configuration: %w", err)
		}

		args.Capability = req.Capability
		args.Reserves = map[dbCluster.DeviceFamily]int64{}
		for _, family := range models.UnitFamilies() {
			args.Reserves[family.ID] = family.Reserve(config)
		}
	}

	return args, nil
}

// PlaceInstance applies the placement stages to req.Candidates and returns the most preferred
// cluster member that remains, with the claim plan on that member, or a nil plan when the request has
// no capability requirement. When a stage excludes every candidate, the error wraps
// ErrNoEligibleCandidate (check with errors.Is) and the reason. Any other failure is returned as-is,
// including the NotFound error for an empty candidates list.
func PlaceInstance(ctx context.Context, tx *db.ClusterTx, req Request) (*db.NodeInfo, *ClaimPlan, error) {
	args, err := newPlacementArgs(ctx, tx, req)
	if err != nil {
		return nil, nil, err
	}

	stages := []engine.Stage{
		{
			Label:     "cluster group",
			Condition: filters.HasClusterGroupWithoutPlacementGroup,
			Filter:    filters.FilterByClusterGroup,
		},
		capabilityStage,
		{
			Label:     "placement group members",
			Condition: filters.HasPlacementGroup,
			Filter:    filters.LoadPlacementGroupMembers,
		},
		{
			Label:     "excluded failure domains",
			Condition: filters.HasPlacementGroupAndExcludedFailureDomains,
			Filter:    filters.FilterByClusterFailureDomains,
		},
		{
			Label:     "placement policy and rigor",
			Condition: filters.HasPlacementGroup,
			Filter:    filters.FilterByPolicyAndRigor,
		},
		{
			Label:     "spread within failure domain",
			Condition: filters.HasFailureDomainScope,
			Filter:    filters.FilterBySpreadWithinDomain,
		},
		projectMemberLimitStage,
		{
			Label:  "least loaded order",
			Filter: filters.OrderByLeastLoaded,
		},
		claimStage,
	}

	placementEngine := engine.New(ctx, tx, args, req.Candidates)
	for _, stage := range stages {
		err := placementEngine.Apply(stage)
		if err != nil {
			return nil, nil, placementError(err)
		}
	}

	member, err := placementEngine.Result()
	if err != nil {
		return nil, nil, err
	}

	return member, args.ClaimPlan, nil
}

// PlanClaim runs the capability stages on target alone, for an instance that a client placed on target. It returns
// a nil plan when the request has no capability requirement. The error wraps ErrNoEligibleCandidate when target
// cannot supply a required unit.
func PlanClaim(ctx context.Context, tx *db.ClusterTx, target db.NodeInfo, req Request) (*ClaimPlan, error) {
	args, err := newPlacementArgs(ctx, tx, req)
	if err != nil {
		return nil, err
	}

	placementEngine := engine.New(ctx, tx, args, []db.NodeInfo{target})
	for _, stage := range []engine.Stage{capabilityStage, claimStage} {
		err := placementEngine.Apply(stage)
		if err != nil {
			return nil, placementError(err)
		}
	}

	return args.ClaimPlan, nil
}

// placementError wraps the error of a stage that legitimately left no candidate in
// ErrNoEligibleCandidate, and returns any other error as-is.
func placementError(err error) error {
	_, isNoCandidates := errors.AsType[*filters.NoCandidatesError](err)
	if !isNoCandidates {
		return err
	}

	return fmt.Errorf("%w: %w", ErrNoEligibleCandidate, err)
}

// CheckProjectMemberLimit applies limits.placement.hosts.max of project to an instance that a client
// placed on target. Only the project member limit stage runs. The error wraps ErrNoEligibleCandidate
// when target would push the project over the limit.
func CheckProjectMemberLimit(ctx context.Context, tx *db.ClusterTx, target db.NodeInfo, project api.Project) error {
	args, err := newPlacementArgs(ctx, tx, Request{Project: project})
	if err != nil {
		return err
	}

	err = engine.New(ctx, tx, args, []db.NodeInfo{target}).Apply(projectMemberLimitStage)
	if err != nil {
		return placementError(err)
	}

	return nil
}

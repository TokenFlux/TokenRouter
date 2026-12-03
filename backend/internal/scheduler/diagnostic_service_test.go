package scheduler

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// simulatedGroupDiagnosticSource supplies a basic persisted group and two
// priority-separated providers for draft override preview tests.
type simulatedGroupDiagnosticSource struct {
	group     *DiagnosticGroup     // persisted group configuration
	providers []DiagnosticProvider // group provider pool
}

// TestDiagnosticPolicySignalsOnlyReturnsContextualOrEnabledStrategies compares
// an empty baseline with session affinity and active subscription policy. It
// checks signal counts, order, and states while the baseline retains only the
// unevaluated capability signal.
func TestDiagnosticPolicySignalsOnlyReturnsContextualOrEnabledStrategies(t *testing.T) {
	group := &DiagnosticGroup{ID: 601, Advanced: true}
	effective := policy.EffectiveSettings{}

	// Baseline diagnostics mark capability checks as unevaluated when their
	// request inputs are missing.
	baselineSignals := diagnosticPolicySignals(group, AdvancedSchedulerScoreDiagnosticRequest{}, effective, diagnosticPolicyOutcome{})
	require.Len(t, baselineSignals, 1)
	require.Equal(t, "request_capabilities", baselineSignals[0].Key)
	require.Equal(t, "not_evaluated", baselineSignals[0].State)

	effective.StickyWeightedEnabled = true
	effective.SubscriptionPriorityEnabled = true
	signals := diagnosticPolicySignals(group, AdvancedSchedulerScoreDiagnosticRequest{StickyProviderID: 99}, effective, diagnosticPolicyOutcome{
		sessionStickyState:     "weighted",
		subscriptionPoolActive: true,
	})
	require.Len(t, signals, 3)
	require.Equal(t, "session_sticky", signals[0].Key)
	require.Equal(t, "weighted", signals[0].State)
	require.Equal(t, "subscription_priority", signals[1].Key)
	require.Equal(t, "active_pool", signals[1].State)
}

// TestDiagnosticWeightedPreviousResponseIsIgnoredOutsideOpenAI supplies a
// Gemini provider as both simulated affinities under weighted policy. It
// checks ignored previous-response affinity, weighted session affinity, and
// the absence of a forced provider.
func TestDiagnosticWeightedPreviousResponseIsIgnoredOutsideOpenAI(t *testing.T) {
	group := &DiagnosticGroup{ID: 602, Advanced: true}
	outcome := diagnosticHardStickyPolicyOutcome(
		[]*DiagnosticProvider{{ID: 99, Platform: capability.PlatformGemini}},
		group,
		AdvancedSchedulerScoreDiagnosticRequest{PreviousResponseProviderID: 99, StickyProviderID: 99},
		policy.EffectiveSettings{StickyWeightedEnabled: true},
		nil,
		policy.StickyEscapeConfig{},
	)

	require.Zero(t, outcome.forcedProviderID)
	require.Equal(t, "ignored", outcome.previousResponseState)
	require.Equal(t, "weighted", outcome.sessionStickyState)
}

// TestDiagnosticDisabledProviderReason supplies an active group member whose
// scheduling flag is false. It requires the provider_disabled reason,
// protecting the identifier used to explain that eligibility rejection.
func TestDiagnosticDisabledProviderReason(t *testing.T) {
	value := &DiagnosticProvider{ID: 7, Status: "active", Schedulable: false, GroupIDs: []int64{1}}
	require.Equal(t, "provider_disabled", diagnosticBaseHardFilterReason(value, &DiagnosticGroup{ID: 1}, time.Now()))
}

// TestDiagnosticPolicySignalsReportsIsolationAndStandbySpillover supplies a
// tiered-spillover outcome containing both degraded probation and deferred
// standby counts. It verifies that health isolation and priority tier deferral
// emit contextual policy signals ahead of request_capabilities.
func TestDiagnosticPolicySignalsReportsIsolationAndStandbySpillover(t *testing.T) {
	group := &DiagnosticGroup{ID: 603, Advanced: true}
	signals := diagnosticPolicySignals(group, AdvancedSchedulerScoreDiagnosticRequest{}, policy.EffectiveSettings{
		PriorityMode: policy.PriorityModeTieredSpillover,
	}, diagnosticPolicyOutcome{
		standbyDeferredCount:   2,
		degradedProbationCount: 1,
	})
	require.Len(t, signals, 3)
	require.Equal(t, "health_pool_isolation", signals[0].Key)
	require.Equal(t, "isolated", signals[0].State)
	require.Equal(t, "priority_tier_spillover", signals[1].Key)
	require.Equal(t, "standby_deferred", signals[1].State)
	require.Equal(t, "request_capabilities", signals[2].Key)
}

// TestDiagnosticTTFTMetricAlignsUnobservedFailurePenaltyWithScorer evaluates a
// candidate without successful TTFT samples after one error and after sustained
// consecutive errors. It verifies that a single failure retains neutral latency
// explanation while sustained unobserved failures report the zero penalty factor.
func TestDiagnosticTTFTMetricAlignsUnobservedFailurePenaltyWithScorer(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	stats := NewRuntimeStats(func() time.Time { return now })
	weights := policy.ScoreWeights{TTFT: 1.0}
	providers := []*ScoreProvider{{ID: 1, Priority: 1}}

	stats.Report(1, false, nil)
	scoredSingle, _, ranges := ScoreCandidatesWithRanges(providers, nil, stats, weights, ScoreInput{}, now)
	require.Len(t, scoredSingle, 1)
	singleMetric := diagnosticTTFTMetric(&scoredSingle[0], ranges, weights)
	require.Equal(t, 0.5, singleMetric.NormalizedValue)
	require.True(t, singleMetric.Neutral)
	require.Contains(t, singleMetric.Normalization, "0.5000")

	stats.Report(1, false, nil)
	stats.Report(1, false, nil)
	scoredSustained, _, ranges := ScoreCandidatesWithRanges(providers, nil, stats, weights, ScoreInput{}, now)
	require.Len(t, scoredSustained, 1)
	sustainedMetric := diagnosticTTFTMetric(&scoredSustained[0], ranges, weights)
	require.Equal(t, 0.0, sustainedMetric.NormalizedValue)
	require.False(t, sustainedMetric.Neutral)
	require.Contains(t, sustainedMetric.Normalization, "0.0000")
}

// TestDiagnosticServiceGetDetailSimulatesDraftOverridesOnBasicGroup previews
// unsaved draft overrides on a persisted basic group and supplies invalid or
// overflowing override payloads. It verifies that valid drafts simulate the
// candidate pool accurately while invalid modes or overflowing weight sums fail.
func TestDiagnosticServiceGetDetailSimulatesDraftOverridesOnBasicGroup(t *testing.T) {
	now := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	source := simulatedGroupDiagnosticSource{
		group: &DiagnosticGroup{ID: 88, Name: "draft-group", Advanced: false},
		providers: []DiagnosticProvider{
			{ID: 1, Name: "p1", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: true, Priority: 1, LoadFactor: 10, GroupIDs: []int64{88}},
			{ID: 2, Name: "p2", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: true, Priority: 5, LoadFactor: 10, GroupIDs: []int64{88}},
		},
	}
	defaults := DefaultParameters()
	svc := NewDiagnosticService(source, nil, DiagnosticPorts{
		Now: func() time.Time { return now },
		Effective: func(_ context.Context, g *DiagnosticGroup) (policy.EffectiveSettings, policy.RuntimeSettings) {
			var overrides policy.GroupAdvancedSchedulerOverrides
			if g != nil && g.UsesAdvancedScheduler() {
				overrides = g.AdvancedSchedulerOverrides
			}
			return policy.ResolveEffective(defaults.TopK, defaults.Weights, defaults.Runtime, overrides), defaults.Runtime
		},
	})

	weightedMode := policy.PriorityModeWeighted
	res, err := svc.GetDetail(context.Background(), 1, AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 88,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			PriorityMode: &weightedMode,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, res.Detail)
	require.True(t, res.Detail.Context.SimulatedOverrides)
	require.False(t, res.Detail.Context.Baseline)
	require.Len(t, res.Detail.CandidatePool.Candidates, 2)
	require.Equal(t, CandidatePoolStateActive, res.Detail.CandidatePool.Candidates[1].PoolState)

	badMode := "invalid_mode"
	_, err = svc.GetDetail(context.Background(), 1, AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 88,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			PriorityMode: &badMode,
		},
	})
	require.ErrorContains(t, err, "invalid overrides")

	hugeWeight := 1e308
	_, err = svc.GetDetail(context.Background(), 1, AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 88,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			WeightPriority: &hugeWeight,
			WeightLoad:     &hugeWeight,
		},
	})
	require.ErrorContains(t, err, "invalid overrides")
}

// GetProvider returns a shallow copy of the matching provider record by ID.
func (s simulatedGroupDiagnosticSource) GetProvider(_ context.Context, id int64) (*DiagnosticProvider, error) {
	for i := range s.providers {
		if s.providers[i].ID == id {
			cp := s.providers[i]
			return &cp, nil
		}
	}
	return nil, nil
}

// GetGroup returns a shallow copy of the persisted group when ID matches.
func (s simulatedGroupDiagnosticSource) GetGroup(_ context.Context, id int64) (*DiagnosticGroup, error) {
	if s.group != nil && s.group.ID == id {
		cp := *s.group
		return &cp, nil
	}
	return nil, nil
}

// ListProvidersForSchedulerScoreFilter clones all configured providers for exclusion inspection.
func (s simulatedGroupDiagnosticSource) ListProvidersForSchedulerScoreFilter(context.Context, string, string, string, string, int64, string) ([]DiagnosticProvider, error) {
	return slices.Clone(s.providers), nil
}

// ListSchedulableProvidersForAdvancedSchedulerScore clones all configured providers for candidate scoring.
func (s simulatedGroupDiagnosticSource) ListSchedulableProvidersForAdvancedSchedulerScore(context.Context, *int64, string) ([]DiagnosticProvider, error) {
	return slices.Clone(s.providers), nil
}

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
	baselineSignals := diagnosticPolicySignals(group, policy.AdvancedSchedulerScoreDiagnosticRequest{}, effective, diagnosticPolicyOutcome{})
	require.Len(t, baselineSignals, 1)
	require.Equal(t, "request_capabilities", baselineSignals[0].Key)
	require.Equal(t, "not_evaluated", baselineSignals[0].State)

	effective.StickyWeightedEnabled = true
	effective.SubscriptionPriorityEnabled = true
	signals := diagnosticPolicySignals(group, policy.AdvancedSchedulerScoreDiagnosticRequest{StickyProviderID: 99}, effective, diagnosticPolicyOutcome{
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
	outcome := diagnosticHardStickyPolicyOutcomeAt(
		[]*DiagnosticProvider{{ID: 99, Platform: capability.PlatformGemini}},
		group,
		policy.AdvancedSchedulerScoreDiagnosticRequest{PreviousResponseProviderID: 99, StickyProviderID: 99},
		policy.EffectiveSettings{StickyWeightedEnabled: true},
		nil,
		policy.StickyEscapeConfig{},
		time.Time{},
		"",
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
	signals := diagnosticPolicySignals(group, policy.AdvancedSchedulerScoreDiagnosticRequest{}, policy.EffectiveSettings{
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
	res, err := svc.GetDetail(context.Background(), 1, policy.AdvancedSchedulerScoreDiagnosticRequest{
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
	_, err = svc.GetDetail(context.Background(), 1, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 88,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			PriorityMode: &badMode,
		},
	})
	require.ErrorContains(t, err, "invalid overrides")

	hugeWeight := 1e308
	_, err = svc.GetDetail(context.Background(), 1, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 88,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			WeightPriority: &hugeWeight,
			WeightLoad:     &hugeWeight,
		},
	})
	require.ErrorContains(t, err, "invalid overrides")
}

// TestDiagnosticServiceGetDetailExplainsEveryCandidateAndExclusion previews a
// subscription-preferred pool containing a disabled and a deferred regular
// provider. It verifies that each ranked candidate's factors reproduce its
// scores, the target factors match its metrics, and each excluded provider is
// listed once under the reason counted in ExclusionReasons.
func TestDiagnosticServiceGetDetailExplainsEveryCandidateAndExclusion(t *testing.T) {
	now := time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC)
	source := simulatedGroupDiagnosticSource{
		group: &DiagnosticGroup{ID: 89, Name: "compare-group", Advanced: true},
		providers: []DiagnosticProvider{
			{ID: 1, Name: "sub-a", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: true, SubscriptionPriority: true, Priority: 1, LoadFactor: 10, GroupIDs: []int64{89}},
			{ID: 2, Name: "sub-b", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: true, SubscriptionPriority: true, Priority: 5, LoadFactor: 10, GroupIDs: []int64{89}},
			{ID: 3, Name: "regular", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: true, Priority: 1, LoadFactor: 10, GroupIDs: []int64{89}},
			{ID: 4, Name: "disabled", Platform: capability.PlatformOpenAI, Status: "active", Schedulable: false, Priority: 1, LoadFactor: 10, GroupIDs: []int64{89}},
		},
	}
	defaults := DefaultParameters()
	svc := NewDiagnosticService(source, nil, DiagnosticPorts{
		Now: func() time.Time { return now },
		Effective: func(_ context.Context, g *DiagnosticGroup) (policy.EffectiveSettings, policy.RuntimeSettings) {
			return policy.ResolveEffective(defaults.TopK, defaults.Weights, defaults.Runtime, g.AdvancedSchedulerOverrides), defaults.Runtime
		},
	})

	subscriptionPriority := true
	weightedMode := policy.PriorityModeWeighted
	res, err := svc.GetDetail(context.Background(), 2, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: 89,
		Overrides: &policy.GroupAdvancedSchedulerOverrides{
			SubscriptionPriorityEnabled: &subscriptionPriority,
			PriorityMode:                &weightedMode,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, res.Detail)
	pool := res.Detail.CandidatePool

	require.Len(t, pool.Candidates, 2)
	for _, candidate := range pool.Candidates {
		require.Len(t, candidate.Factors, 7)
		unscaled := 0.0
		for _, factor := range candidate.Factors {
			require.InDelta(t, factor.Weight*factor.NormalizedValue, factor.WeightedContribution, 1e-9)
			unscaled += factor.WeightedContribution
		}
		require.InDelta(t, unscaled*candidate.HealthMultiplier, candidate.BaseScore, 1e-9)
		require.InDelta(t, candidate.BaseScore+candidate.StickyBonus, candidate.FinalScore, 1e-9)
	}

	target := pool.Candidates[slices.IndexFunc(pool.Candidates, func(c policy.AdvancedSchedulerScoreDiagnosticCandidate) bool { return c.ID == 2 })]
	require.Len(t, res.Detail.Metrics, len(target.Factors))
	for i, metric := range res.Detail.Metrics {
		require.Equal(t, metric.Key, target.Factors[i].Key)
		require.Equal(t, metric.RawValue, target.Factors[i].RawValue)
		require.Equal(t, metric.WeightedContribution, target.Factors[i].WeightedContribution)
	}

	require.Equal(t, len(pool.ExcludedProviders), pool.ExcludedCandidates)
	reasonsByID := make(map[int64]string, len(pool.ExcludedProviders))
	counted := make(map[string]int, len(pool.ExclusionReasons))
	for _, excluded := range pool.ExcludedProviders {
		require.NotContains(t, reasonsByID, excluded.ID)
		reasonsByID[excluded.ID] = excluded.Reason
		counted[excluded.Reason]++
	}
	require.Equal(t, pool.ExclusionReasons, counted)
	require.Equal(t, map[int64]string{3: "subscription_priority_deferred", 4: "provider_disabled"}, reasonsByID)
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

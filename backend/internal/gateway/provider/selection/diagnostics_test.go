package selection

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	routingtestkit "github.com/TokenFlux/TokenRouter/internal/routing/testkit"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// advancedSchedulerDiagnosticSourceStub supplies separate overview records and
// eligible pools to diagnostic tests.
type advancedSchedulerDiagnosticSourceStub struct {
	provider *gatewayprovider.ExecutionProvider // diagnostic detail target
	group    *routing.Group                     // configured scoring group
	// providers includes the diagnostic source pool, while pool supplies its
	// schedulable scoring subset. Tests vary them separately to verify complete exclusion counts.
	providers []gatewayprovider.ExecutionProvider // unpaged diagnostic source pool
	pool      []gatewayprovider.ExecutionProvider // eligible scoring candidate pool
}

// advancedSchedulerDiagnosticConcurrencyCache records batch load requests and
// returns idle provider observations.
type advancedSchedulerDiagnosticConcurrencyCache struct {
	schedulercore.ConcurrencyCache                                           // unused slot operations panic
	requests                       [][]schedulercore.ProviderWithConcurrency // copied load request batches
}

// diagnosticWindowCache supplies configured batch cost observations for
// diagnostic window eligibility tests.
type diagnosticWindowCache struct {
	billing.WindowCostCache                   // unused cache operations panic
	costs                   map[int64]float64 // configured provider window costs
}

// diagnosticWindowSource returns empty usage windows when diagnostic cache
// fixtures need a source.
type diagnosticWindowSource struct{}

// GetProvidersLoadBatch records a copied batch input and returns idle loads
// keyed by provider ID. The recorded slice stays independent of caller changes,
// allowing assertions on the effective load denominator.
func (c *advancedSchedulerDiagnosticConcurrencyCache) GetProvidersLoadBatch(_ context.Context, providers []schedulercore.ProviderWithConcurrency) (map[int64]*schedulercore.ProviderLoadInfo, error) {
	c.requests = append(c.requests, append([]schedulercore.ProviderWithConcurrency(nil), providers...))
	result := make(map[int64]*schedulercore.ProviderLoadInfo, len(providers))
	for _, provider := range providers {
		result[provider.ID] = &schedulercore.ProviderLoadInfo{ProviderID: provider.ID}
	}
	return result, nil
}

// GetProvider returns the source fixture's configured target pointer for
// diagnostic detail tests.
func (s *advancedSchedulerDiagnosticSourceStub) GetProvider(_ context.Context, _ int64) (*gatewayprovider.ExecutionProvider, error) {
	return s.provider, nil
}

// GetGroup returns the source fixture's configured group pointer for diagnostic
// settings tests.
func (s *advancedSchedulerDiagnosticSourceStub) GetGroup(_ context.Context, _ int64) (*routing.Group, error) {
	return s.group, nil
}

// ListProvidersForSchedulerScoreFilter prepares each fixture target for the
// requested group and returns its candidate slice. A nonpositive group uses the
// configured group when present; other filters are ignored by this fixture.
func (s *advancedSchedulerDiagnosticSourceStub) ListProvidersForSchedulerScoreFilter(ctx context.Context, _, _, _, _ string, groupID int64, _ string) ([]gatewayprovider.ExecutionProvider, error) {
	if groupID <= 0 && s.group != nil {
		groupID = s.group.ID
	}
	for i := range s.providers {
		prepareSelectionFixtureProvider(ctx, &s.providers[i], &groupID)
	}
	return s.providers, nil
}

// ListSchedulableProvidersForAdvancedSchedulerScore prepares the fixture's
// eligible pool using the supplied group. Its platform argument is ignored, and
// the same slice storage is returned for the diagnostic core's candidate
// calculations.
func (s *advancedSchedulerDiagnosticSourceStub) ListSchedulableProvidersForAdvancedSchedulerScore(ctx context.Context, groupID *int64, _ string) ([]gatewayprovider.ExecutionProvider, error) {
	for i := range s.pool {
		prepareSelectionFixtureProvider(ctx, &s.pool[i], groupID)
	}
	return s.pool, nil
}

// advancedSchedulerDiagnosticBool returns a pointer used to represent a
// supplied boolean override.
func advancedSchedulerDiagnosticBool(value bool) *bool {
	return &value
}

// advancedSchedulerDiagnosticInt returns a pointer used to represent a supplied
// integer override.
func advancedSchedulerDiagnosticInt(value int) *int {
	return &value
}

// advancedSchedulerDiagnosticFloat returns a pointer used to represent a
// supplied scoring weight.
func advancedSchedulerDiagnosticFloat(value float64) *float64 {
	return &value
}

// advancedSchedulerDiagnosticString returns a pointer used to represent a
// supplied string override.
func advancedSchedulerDiagnosticString(value string) *string {
	return &value
}

// findAdvancedSchedulerDiagnosticMetric returns the first fixture metric
// matching key. Missing entries return nil, and the result points into the
// supplied slice so assertions inspect the exact diagnostic metric.
func findAdvancedSchedulerDiagnosticMetric(metrics []policy.AdvancedSchedulerScoreDiagnosticMetric, key string) *policy.AdvancedSchedulerScoreDiagnosticMetric {
	for index := range metrics {
		if metrics[index].Key == key {
			return &metrics[index]
		}
	}
	return nil
}

// findAdvancedSchedulerDiagnosticSetting returns the first effective-setting
// entry matching key. Missing entries return nil; populated results point into
// the supplied diagnostic slice for source and value assertions.
func findAdvancedSchedulerDiagnosticSetting(settings []policy.AdvancedSchedulerScoreDiagnosticSetting, key string) *policy.AdvancedSchedulerScoreDiagnosticSetting {
	for index := range settings {
		if settings[index].Key == key {
			return &settings[index]
		}
	}
	return nil
}

// findAdvancedSchedulerDiagnosticPolicy returns the first diagnostic policy
// signal matching key. Missing signals return nil, while populated results
// point into the caller's slice for the fixture's policy-state assertions.
func findAdvancedSchedulerDiagnosticPolicy(signals []policy.AdvancedSchedulerScoreDiagnosticPolicySignal, key string) *policy.AdvancedSchedulerScoreDiagnosticPolicySignal {
	for index := range signals {
		if signals[index].Key == key {
			return &signals[index]
		}
	}
	return nil
}

// TestAdvancedSchedulerScoreDiagnosticService_UsesActualFormulaAndSafeDTO sets
// explicit group weights and sticky bonus with a credential-bearing target.
// Detail exposes the production formula, probabilities, neutral signals, and
// setting sources while serialized output excludes credentials.
func TestAdvancedSchedulerScoreDiagnosticService_UsesActualFormulaAndSafeDTO(t *testing.T) {
	group := &routing.Group{
		ID:   301,
		Name: "advanced",

		SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			PriorityMode:           advancedSchedulerDiagnosticString(policy.PriorityModeWeighted),
			StickyWeightedEnabled:  advancedSchedulerDiagnosticBool(true),
			LBTopK:                 advancedSchedulerDiagnosticInt(2),
			WeightPriority:         advancedSchedulerDiagnosticFloat(2),
			WeightLoad:             advancedSchedulerDiagnosticFloat(1),
			WeightQueue:            advancedSchedulerDiagnosticFloat(0),
			WeightErrorRate:        advancedSchedulerDiagnosticFloat(0),
			WeightTTFT:             advancedSchedulerDiagnosticFloat(0),
			WeightReset:            advancedSchedulerDiagnosticFloat(0),
			WeightQuotaHeadroom:    advancedSchedulerDiagnosticFloat(0),
			WeightPreviousResponse: advancedSchedulerDiagnosticFloat(0),
			WeightSessionSticky:    advancedSchedulerDiagnosticFloat(3),
		},
	}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 101,
			Name:           "target",
			Platform:       capability.PlatformGemini,
			Type:           capability.ProviderTypeOAuth,
			Status:         billing.StatusActive,
			Schedulable:    true,
			Priority:       1,
			Credentials:    map[string]any{"model_whitelist": []string{"*"}, "access_token": "secret-token"},
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	other := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 102,
			Name:        "other",
			Platform:    capability.PlatformGemini,
			Type:        capability.ProviderTypeOAuth,
			Status:      billing.StatusActive,
			Schedulable: true,
			Priority:    2,
		},
	}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider:  target,
		group:     group,
		providers: []gatewayprovider.ExecutionProvider{*target, other},
		pool:      []gatewayprovider.ExecutionProvider{*target, other},
	}

	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID:          group.ID,
		StickyProviderID: target.Record.ID,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Detail)
	require.True(t, result.Detail.Eligible)
	require.NotNil(t, result.Detail.Score)
	// Floating score and probability arithmetic can round at the sixth decimal.
	require.InDelta(t, 2.5, result.Detail.Score.BaseScore, 0.000001)
	require.InDelta(t, 3, result.Detail.Score.StickyBonus, 0.000001)
	require.InDelta(t, 5.5, result.Detail.Score.FinalScore, 0.000001)
	require.Equal(t, "v2", result.CalculationVersion)
	require.Equal(t, "top_k_weighted", result.Detail.Score.SelectionMode)
	require.Equal(t, "active", result.Detail.Score.PoolState)
	require.NotNil(t, result.Detail.Score.HealthMultiplier)
	require.InDelta(t, 1.0, *result.Detail.Score.HealthMultiplier, 0.000001)
	require.NotNil(t, result.Detail.Score.SelectionWeight)
	// BaseWeightSum = 3.0 yields SamplingCushion = 0.75, so 5.5 - 0.5 + 0.75 = 5.75
	// against peer weight 0.75 (sum = 6.50).
	require.InDelta(t, 5.75, *result.Detail.Score.SelectionWeight, 0.000001)
	require.NotNil(t, result.Detail.Score.SelectionProbability)
	require.InDelta(t, 5.75/6.50, *result.Detail.Score.SelectionProbability, 0.000001)
	require.Contains(t, result.Detail.Score.Formula, "2.0000×1.0000")

	loadMetric := findAdvancedSchedulerDiagnosticMetric(result.Detail.Metrics, "load")
	require.NotNil(t, loadMetric)
	require.True(t, loadMetric.Neutral)
	require.False(t, loadMetric.Available)
	// Allow sixth-decimal rounding when checking the neutral floating load factor.
	require.InDelta(t, 0.5, loadMetric.NormalizedValue, 0.000001)

	errorMetric := findAdvancedSchedulerDiagnosticMetric(result.Detail.Metrics, "error_rate")
	require.NotNil(t, errorMetric)
	require.True(t, errorMetric.Neutral)
	require.Equal(t, "0%（未观测）", errorMetric.RawValue)
	// Allow sixth-decimal rounding when checking the unobserved floating health factor.
	require.InDelta(t, 1.0, errorMetric.NormalizedValue, 0.000001)
	require.Contains(t, errorMetric.Normalization, "错误率按 0% 计算")

	prioritySetting := findAdvancedSchedulerDiagnosticSetting(result.Detail.EffectiveSettings, "weight_priority")
	require.NotNil(t, prioritySetting)
	require.Equal(t, "group_override", prioritySetting.Source)
	require.Equal(t, "2.0000", prioritySetting.Value)

	payload, marshalErr := json.Marshal(result)
	require.NoError(t, marshalErr)
	require.NotContains(t, string(payload), "credentials")
	require.NotContains(t, string(payload), "secret-token")
	require.NotContains(t, strings.ToLower(string(payload)), "access_token")
}

// TestAdvancedSchedulerScoreDiagnosticService_UsesProcessConfigBeforeFallback
// supplies process-level Top-K and priority weight with an advanced group.
// Detail uses those values and reports their source, protecting process
// defaults before runtime or group overrides.
func TestAdvancedSchedulerScoreDiagnosticService_UsesProcessConfigBeforeFallback(t *testing.T) {
	group := &routing.Group{ID: 501, Name: "advanced", SchedulerType: accessview.GroupSchedulerTypeAdvanced}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 5011,
			Name:           "target",
			Platform:       capability.PlatformGemini,
			Status:         billing.StatusActive,
			Schedulable:    true,
			Priority:       1,
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	other := gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 5012, Name: "other", Platform: capability.PlatformGemini, Status: billing.StatusActive, Schedulable: true, Priority: 2}}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider:  target,
		group:     group,
		providers: []gatewayprovider.ExecutionProvider{*target, other},
		pool:      []gatewayprovider.ExecutionProvider{*target, other},
	}
	cfg := &config.Config{Scheduling: config.SchedulingConfig{Advanced: config.GatewayAdvancedSchedulerConfig{
		LBTopK:       1,
		ScoreWeights: config.GatewayAdvancedSchedulerScoreWeights{Priority: 4},
	}}}

	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil), cfg)

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID})
	require.NoError(t, err)
	require.NotNil(t, result.Detail)
	require.NotNil(t, result.Detail.Score)
	// Process-weight scoring uses floating arithmetic with sixth-decimal rounding tolerance.
	require.InDelta(t, 4, result.Detail.Score.BaseScore, 0.000001)
	require.Equal(t, 1, result.Detail.CandidatePool.TopK)
	prioritySetting := findAdvancedSchedulerDiagnosticSetting(result.Detail.EffectiveSettings, "weight_priority")
	require.NotNil(t, prioritySetting)
	require.Equal(t, "process_default", prioritySetting.Source)
}

// TestAdvancedSchedulerScoreDiagnosticService_HardStickyForcesProviderOutsideTopK
// gives the sticky provider a lower rank with weighted stickiness disabled.
// Diagnostics retain its rank but show forced selection probability and the
// hard-affinity policy state.
func TestAdvancedSchedulerScoreDiagnosticService_HardStickyForcesProviderOutsideTopK(t *testing.T) {
	group := &routing.Group{
		ID:   701,
		Name: "advanced",

		SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			StickyWeightedEnabled: advancedSchedulerDiagnosticBool(false),
			LBTopK:                advancedSchedulerDiagnosticInt(1),
			WeightPriority:        advancedSchedulerDiagnosticFloat(1),
			WeightLoad:            advancedSchedulerDiagnosticFloat(0),
			WeightQueue:           advancedSchedulerDiagnosticFloat(0),
			WeightErrorRate:       advancedSchedulerDiagnosticFloat(0),
			WeightTTFT:            advancedSchedulerDiagnosticFloat(0),
			WeightReset:           advancedSchedulerDiagnosticFloat(0),
			WeightQuotaHeadroom:   advancedSchedulerDiagnosticFloat(0),
		},
	}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 7011, Name: "sticky", Platform: capability.PlatformGemini, Status: billing.StatusActive,
			Schedulable: true, Priority: 100, ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	best := gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 7012, Name: "best", Platform: capability.PlatformGemini, Status: billing.StatusActive, Schedulable: true, Priority: 1}}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider: target, group: group, providers: []gatewayprovider.ExecutionProvider{*target, best}, pool: []gatewayprovider.ExecutionProvider{best, *target},
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: group.ID, StickyProviderID: target.Record.ID,
	})

	require.NoError(t, err)
	require.True(t, result.Detail.Eligible)
	require.NotNil(t, result.Detail.Score)
	require.False(t, result.Detail.Score.InTopK)
	require.Equal(t, "sticky_forced_first", result.Detail.Score.SelectionMode)
	require.NotNil(t, result.Detail.Score.SelectionProbability)
	require.Equal(t, 1.0, *result.Detail.Score.SelectionProbability)
	signal := findAdvancedSchedulerDiagnosticPolicy(result.Detail.PolicySignals, "session_sticky")
	require.NotNil(t, signal)
	require.Equal(t, "forced_first", signal.State)
}

// TestAdvancedSchedulerScoreDiagnosticService_SubscriptionPriorityUsesSubscriptionPool
// places a regular target beside an eligible ChatGPT subscription with
// subscription priority enabled. Detail marks the regular target deferred and
// computes candidates and exclusions from the subscription pool.
func TestAdvancedSchedulerScoreDiagnosticService_SubscriptionPriorityUsesSubscriptionPool(t *testing.T) {
	group := &routing.Group{
		ID:   801,
		Name: "advanced",

		SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			SubscriptionPriorityEnabled: advancedSchedulerDiagnosticBool(true),
		},
	}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 8011, Name: "regular", Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
			Status: billing.StatusActive, Schedulable: true, ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	subscription := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 8012, Name: "subscription", Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
			Status: billing.StatusActive, Schedulable: true, Credentials: map[string]any{"model_whitelist": []string{"*"}, "plan_type": "plus"},
		},
	}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider: target, group: group, providers: []gatewayprovider.ExecutionProvider{*target, subscription}, pool: []gatewayprovider.ExecutionProvider{*target, subscription},
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID})

	require.NoError(t, err)
	require.False(t, result.Detail.Eligible)
	require.Contains(t, result.Detail.HardFilterReasons, "subscription_priority_deferred")
	require.Equal(t, 2, result.Detail.CandidatePool.TotalCandidates)
	require.Equal(t, 1, result.Detail.CandidatePool.EligibleCandidates)
	require.Equal(t, 1, result.Detail.CandidatePool.ExclusionReasons["subscription_priority_deferred"])
	require.Equal(t, subscription.Record.ID, result.Detail.CandidatePool.Candidates[0].ID)
	signal := findAdvancedSchedulerDiagnosticPolicy(result.Detail.PolicySignals, "subscription_priority")
	require.NotNil(t, signal)
	require.Equal(t, "active_pool", signal.State)
}

// TestAdvancedSchedulerScoreDiagnosticService_CountsMoreThanOneThousandExcludedProviders
// supplies one active target and more than a thousand inactive records. Detail
// counts the entire unpaged source pool, protecting complete exclusion totals
// beyond pagination-sized fixtures.
func TestAdvancedSchedulerScoreDiagnosticService_CountsMoreThanOneThousandExcludedProviders(t *testing.T) {
	group := &routing.Group{ID: 901, Name: "advanced", SchedulerType: accessview.GroupSchedulerTypeAdvanced}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 9011, Name: "target", Platform: capability.PlatformGemini, Status: billing.StatusActive, Schedulable: true,
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	allProviders := make([]gatewayprovider.ExecutionProvider, 0, 1002)
	allProviders = append(allProviders, *target)
	for index := range 1001 {
		allProviders = append(allProviders, gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: int64(9100 + index), Platform: capability.PlatformGemini, Status: billing.StatusDisabled}})
	}
	source := &advancedSchedulerDiagnosticSourceStub{provider: target, group: group, providers: allProviders, pool: []gatewayprovider.ExecutionProvider{*target}}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID})

	require.NoError(t, err)
	require.Equal(t, 1002, result.Detail.CandidatePool.TotalCandidates)
	require.Equal(t, 1001, result.Detail.CandidatePool.ExcludedCandidates)
	require.Equal(t, 1001, result.Detail.CandidatePool.ExclusionReasons["provider_inactive"])
}

// TestAdvancedSchedulerScoreDiagnosticService_StableSortsLargeCandidatePool
// supplies a reverse-ordered pool with repeated priorities and priority-only
// scores. Diagnostic candidates retain stable priority-then-ID ordering across
// every returned record.
func TestAdvancedSchedulerScoreDiagnosticService_StableSortsLargeCandidatePool(t *testing.T) {
	group := &routing.Group{
		ID: 1001, Name: "advanced", SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			WeightPriority:      advancedSchedulerDiagnosticFloat(1),
			WeightLoad:          advancedSchedulerDiagnosticFloat(0),
			WeightQueue:         advancedSchedulerDiagnosticFloat(0),
			WeightErrorRate:     advancedSchedulerDiagnosticFloat(0),
			WeightTTFT:          advancedSchedulerDiagnosticFloat(0),
			WeightReset:         advancedSchedulerDiagnosticFloat(0),
			WeightQuotaHeadroom: advancedSchedulerDiagnosticFloat(0),
		},
	}
	providers := make([]gatewayprovider.ExecutionProvider, 0, 1101)
	for index := 1100; index >= 0; index-- {
		providers = append(providers, gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: int64(10000 + index), Platform: capability.PlatformGemini, Status: billing.StatusActive,
				Schedulable: true, Priority: index % 7,
			},
		})
	}
	target := &providers[len(providers)-1]
	target.Record.ProviderGroups = []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}}
	source := &advancedSchedulerDiagnosticSourceStub{provider: target, group: group, providers: providers, pool: providers}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID})

	require.NoError(t, err)
	require.Len(t, result.Detail.CandidatePool.Candidates, 1101)
	for index := 1; index < len(result.Detail.CandidatePool.Candidates); index++ {
		previous := result.Detail.CandidatePool.Candidates[index-1]
		current := result.Detail.CandidatePool.Candidates[index]
		require.True(t, previous.Priority < current.Priority ||
			(previous.Priority == current.Priority && previous.ID < current.ID),
			"candidate order must follow score comparator at index %d", index)
	}
}

// TestAdvancedSchedulerScoreDiagnosticService_LoadUsesEffectiveLoadFactor
// configures an effective load factor different from hard concurrency. The
// batch load request uses that factor, protecting the denominator passed to
// diagnostic normalization.
func TestAdvancedSchedulerScoreDiagnosticService_LoadUsesEffectiveLoadFactor(t *testing.T) {
	cache := &advancedSchedulerDiagnosticConcurrencyCache{}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(nil, schedulercore.NewConcurrencyService(cache, schedulercore.Diagnostics{
		Logf:  logging.LegacyPrintf,
		Event: logging.Event,
	},
	)))
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 1101, Concurrency: 2, LoadFactor: advancedSchedulerDiagnosticInt(7)}}

	core, scope := diagnostics.diagnosticCore()
	core.LoadMap(context.Background(), scope.providers([]*gatewayprovider.ExecutionProvider{provider}))

	require.Len(t, cache.requests, 1)
	require.Equal(t, []schedulercore.ProviderWithConcurrency{{ID: provider.Record.ID, MaxConcurrency: 7}}, cache.requests[0])
}

// TestAdvancedSchedulerScoreDiagnosticService_FiltersModelRuntimeBlock gives a
// Gemini target a future cooldown for the requested model. Hard-filter
// diagnosis reports model_runtime_blocked, protecting model-specific runtime
// eligibility in score explanations.
func TestAdvancedSchedulerScoreDiagnosticService_FiltersModelRuntimeBlock(t *testing.T) {
	group := &routing.Group{ID: 1201, SchedulerType: accessview.GroupSchedulerTypeAdvanced}
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 12011, GroupIDs: []int64{1201}, Type: capability.ProviderTypeAPIKey, Platform: capability.PlatformGemini, Status: billing.StatusActive, Schedulable: true,
			Extra: map[string]any{"model_rate_limits": map[string]any{
				"gemini-3-pro": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
			}},
		},
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(nil, nil))

	core, scope := diagnostics.diagnosticCore()
	reason := core.HardFilterReason(
		context.Background(), scope.provider(provider), scope.group(group),
		policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID, RequestedModel: "gemini-3-pro"}, time.Now(),
	)

	require.Equal(t, "model_runtime_blocked", reason)
}

// TestAdvancedSchedulerScoreDiagnosticService_EscapedStickyUsesRegularWindowCostGate
// drives sticky escape with failed feedback and usage inside the sticky
// reserve. Detail applies the ordinary window limit and reports escaped
// affinity, protecting eligibility after escape.
func TestAdvancedSchedulerScoreDiagnosticService_EscapedStickyUsesRegularWindowCostGate(t *testing.T) {
	group := &routing.Group{
		ID: 1301, SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			StickyWeightedEnabled: advancedSchedulerDiagnosticBool(false),
		},
	}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 13011, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeOAuth, Status: billing.StatusActive, Schedulable: true,
			Extra:          map[string]any{"window_cost_limit": 10.0, "window_cost_sticky_reserve": 5.0},
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	other := gatewayprovider.ExecutionProvider{Record: providercore.Record{Credentials: map[string]any{"model_whitelist": []string{"*"}}, LoadLocation: time.LoadLocation, ID: 13012, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeOAuth, Status: billing.StatusActive, Schedulable: true}}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider: target, group: group, providers: []gatewayprovider.ExecutionProvider{*target, other}, pool: []gatewayprovider.ExecutionProvider{*target, other},
	}
	cfg := &config.Config{Scheduling: config.SchedulingConfig{Advanced: config.GatewayAdvancedSchedulerConfig{
		StickyEscapeEnabled:   true,
		StickyEscapeTTFTMs:    15000,
		StickyEscapeErrorRate: 0.55,
	}}}

	feedback := schedulercore.NewRuntimeStats(time.Now)
	for range 4 {
		feedback.Report(target.Record.ID, false, nil)
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))
	diagnostics.feedback = feedback
	diagnostics.schedulerParameters = schedulercore.NewParameters(schedulercore.NewSettingsRuntime(schedulercore.Diagnostics{}), nil, diagnosticParameterDefaults(cfg))
	window := billing.NewWindowCostGuard(&diagnosticWindowCache{costs: map[int64]float64{target.Record.ID: 11}}, diagnosticWindowSource{}, billing.WindowCostGuardOptions{Now: time.Now, Stats: &billing.WindowCostMetrics{}, Log: func(string, ...any) {}, Debug: func(string, ...any) {}})
	diagnostics.gatewayService = NewGeneric(GenericDependencies{Window: window, WindowPrefetchAvailable: true}, DefaultOptions())

	result, err := diagnostics.GetDetail(context.Background(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID: group.ID, StickyProviderID: target.Record.ID,
	})

	require.NoError(t, err)
	require.False(t, result.Detail.Eligible)
	require.Contains(t, result.Detail.HardFilterReasons, "window_cost_exceeded")
	signal := findAdvancedSchedulerDiagnosticPolicy(result.Detail.PolicySignals, "session_sticky")
	require.NotNil(t, signal)
	require.Equal(t, "escaped", signal.State)
}

// TestAdvancedSchedulerScoreDiagnosticService_ParityHardFiltersAndGroupModelMapping
// checks OAuth-only admission, persistent API-key quota exhaustion, group
// protocol routes, read-only scheduling thresholds, and group model mapping.
// Each gate reports its production reason without mutating provider state.
func TestAdvancedSchedulerScoreDiagnosticService_ParityHardFiltersAndGroupModelMapping(t *testing.T) {
	now := time.Now().UTC()

	t.Run("oauth_required", func(t *testing.T) {
		group := &routing.Group{ID: 1401, SchedulerType: accessview.GroupSchedulerTypeAdvanced, RequireOAuthOnly: true}
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				ID: 14011, GroupIDs: []int64{group.ID}, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
				Status: billing.StatusActive, Schedulable: true, LoadLocation: time.LoadLocation,
			},
		}
		core, scope := withDiagnosticParameters(newDiagnosticsForTest(nil, nil)).diagnosticCore()
		reason := core.HardFilterReason(context.Background(), scope.provider(provider), scope.group(group), policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID}, now)
		require.Equal(t, "oauth_required", reason)
	})

	t.Run("quota_exceeded_precedes_model_runtime_blocked", func(t *testing.T) {
		group := &routing.Group{ID: 1402, SchedulerType: accessview.GroupSchedulerTypeAdvanced}
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				ID: 14021, GroupIDs: []int64{group.ID}, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
				Status: billing.StatusActive, Schedulable: true, LoadLocation: time.LoadLocation,
				Credentials: map[string]any{"model_whitelist": []string{"*"}},
				Extra:       map[string]any{"quota_limit": 10.0, "quota_used": 10.0},
			},
		}
		core, scope := withDiagnosticParameters(newDiagnosticsForTest(nil, nil)).diagnosticCore()
		reason := core.HardFilterReason(context.Background(), scope.provider(provider), scope.group(group), policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID, RequestedModel: "gpt-5.4"}, now)
		require.Equal(t, "quota_exceeded", reason)
	})

	t.Run("protocol_unavailable", func(t *testing.T) {
		group := &routing.Group{
			ID:                1403,
			SchedulerType:     accessview.GroupSchedulerTypeAdvanced,
			AllowedProtocols:  []protocol.ProtocolID{protocol.ProtocolAnthropicMessages},
			ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolAnthropicMessages: {}},
		}
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				ID: 14031, GroupIDs: []int64{group.ID}, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
				Status: billing.StatusActive, Schedulable: true, LoadLocation: time.LoadLocation,
				Credentials: map[string]any{"model_whitelist": []string{"*"}},
			},
		}
		core, scope := withDiagnosticParameters(newDiagnosticsForTest(nil, nil)).diagnosticCore()
		reason := core.HardFilterReason(context.Background(), scope.provider(provider), scope.group(group), policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID}, now)
		require.Equal(t, "protocol_unavailable", reason)
	})

	t.Run("read_only_scheduling_threshold", func(t *testing.T) {
		group := &routing.Group{ID: 1404, SchedulerType: accessview.GroupSchedulerTypeAdvanced}
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				ID: 14041, GroupIDs: []int64{group.ID}, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
				Status: billing.StatusActive, Schedulable: true, LoadLocation: time.LoadLocation,
				Credentials: map[string]any{"chatgpt_account_id": "acct-diag", "model_whitelist": []string{"*"}},
				Extra: map[string]any{
					"chatgpt_account_id":     "acct-diag",
					"codex_usage_updated_at": now.Format(time.RFC3339),
					"codex_5h_used_percent":  90.0,
					"codex_5h_reset_at":      now.Add(30 * time.Minute).Format(time.RFC3339),
				},
			},
		}
		health := &provideradapter.UpstreamHealth{
			Core: providercore.NewHealthService(nil, providercore.HealthOptions{
				Now:                  func() time.Time { return now },
				HasThresholdSettings: func() bool { return true },
				Thresholds:           func(context.Context) map[string]int { return map[string]int{capability.PlatformOpenAI: 80} },
			}),
		}
		diagnostics := withDiagnosticParameters(newDiagnosticsForTest(nil, nil))
		diagnostics.openAIGateway = newCompatibleSelectionForTest(CompatibleDependencies{Shared: Shared{Health: health}}, nil)

		core, scope := diagnostics.diagnosticCore()
		reason := core.HardFilterReason(context.Background(), scope.provider(provider), scope.group(group), policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID}, now)
		require.Equal(t, "scheduling_threshold", reason)
		require.Nil(t, provider.Record.TempUnschedulableUntil)
		require.Empty(t, provider.Record.TempUnschedulableReason)
	})

	t.Run("group_model_mapping", func(t *testing.T) {
		group := &routing.Group{ID: 1405, SchedulerType: accessview.GroupSchedulerTypeAdvanced}
		price := 0.01
		pricingSvc := routingtestkit.PricingConfig(group.ID, capability.PlatformOpenAI, routingtestkit.Configuration{
			ID:           91,
			Status:       billing.StatusActive,
			ModelMapping: map[string]string{"client-alias": "gpt-5.4"},
			ModelPricing: []pricing.ModelPricingEntry{{Models: []string{"gpt-5.4"}, InputPrice: &price}},
		})
		provider := &gatewayprovider.ExecutionProvider{
			Record: providercore.Record{
				ID: 14051, GroupIDs: []int64{group.ID}, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
				Status: billing.StatusActive, Schedulable: true, LoadLocation: time.LoadLocation,
				Credentials: map[string]any{"model_whitelist": []string{"gpt-5.4"}},
			},
		}
		diagnostics := withDiagnosticParameters(newDiagnosticsForTest(nil, nil))
		diagnostics.openAIGateway = newCompatibleSelectionForTest(CompatibleDependencies{Shared: Shared{GroupPolicies: pricingSvc}}, nil)

		core, scope := diagnostics.diagnosticCore()
		reason := core.HardFilterReason(context.Background(), scope.provider(provider), scope.group(group), policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID, RequestedModel: "client-alias"}, now)
		require.Empty(t, reason)
	})
}

// newDiagnosticsForTest constructs diagnostics with the supplied source and
// optional concurrency service.
func newDiagnosticsForTest(source DiagnosticSource, concurrency *schedulercore.ConcurrencyService) *Diagnostics {
	return NewDiagnostics(source, Shared{Concurrency: concurrency}, nil, nil)
}

// withDiagnosticParameters installs Parameters using the first optional process
// configuration on the supplied fixture. Omitted configuration uses default
// parameter inputs, and the same Diagnostics pointer is returned for fluent
// test setup.
func withDiagnosticParameters(value *Diagnostics, configs ...*config.Config) *Diagnostics {
	var cfg *config.Config
	if len(configs) > 0 {
		cfg = configs[0]
	}
	value.schedulerParameters = schedulercore.NewParameters(schedulercore.NewSettingsRuntime(schedulercore.Diagnostics{}), nil, diagnosticParameterDefaults(cfg))
	return value
}

// GetWindowCostBatch copies configured costs for requested provider IDs into a
// new map. Unknown IDs are omitted, allowing the billing guard to exercise its
// missing-observation path in diagnostic fixtures.
func (c *diagnosticWindowCache) GetWindowCostBatch(_ context.Context, ids []int64) (map[int64]float64, error) {
	out := make(map[int64]float64)
	for _, id := range ids {
		if value, ok := c.costs[id]; ok {
			out[id] = value
		}
	}
	return out, nil
}

// providers converts fixture target pointers through this diagnostic scope
// while preserving nil input. Each conversion receives its associated target
// ID, and populated results use fresh pointer slice storage.
func (s *diagnosticScope) providers(values []*gatewayprovider.ExecutionProvider) []*schedulercore.DiagnosticProvider {
	if values == nil {
		return nil
	}
	out := make([]*schedulercore.DiagnosticProvider, len(values))
	for i, v := range values {
		out[i] = s.provider(v)
	}
	return out
}

// GetWindow supplies a zero-cost window result for an individual diagnostic
// fixture read.
func (diagnosticWindowSource) GetWindow(context.Context, int64, time.Time) (*billing.WindowCostStats, error) {
	return &billing.WindowCostStats{}, nil
}

// GetWindows supplies an empty batched usage result for diagnostic cache-miss
// fixture reads.
func (diagnosticWindowSource) GetWindows(context.Context, []int64, time.Time) (map[int64]*billing.WindowCostStats, error) {
	return map[int64]*billing.WindowCostStats{}, nil
}

// TestAdvancedSchedulerScoreDiagnosticService_V2IsolatesDegradedAndDefersStandby
// constructs a three-tier group whose primary provider has accumulated repeated
// errors. It verifies that v2 diagnostics isolate the degraded primary into
// probation, promote the next healthy tier, and defer lower standby tiers.
func TestAdvancedSchedulerScoreDiagnosticService_V2IsolatesDegradedAndDefersStandby(t *testing.T) {
	group := &routing.Group{
		ID:            901,
		Name:          "v2-tiered",
		SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AdvancedSchedulerOverrides: policy.GroupAdvancedSchedulerOverrides{
			LBTopK: advancedSchedulerDiagnosticInt(3),
		},
	}
	degradedPrimary := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials:    map[string]any{"model_whitelist": []string{"*"}},
			LoadLocation:   time.LoadLocation,
			ID:             9011,
			Name:           "degraded-primary",
			Platform:       capability.PlatformGemini,
			Type:           capability.ProviderTypeOAuth,
			Status:         billing.StatusActive,
			Schedulable:    true,
			Priority:       1,
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	healthySecondary := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials:    map[string]any{"model_whitelist": []string{"*"}},
			LoadLocation:   time.LoadLocation,
			ID:             9012,
			Name:           "healthy-secondary",
			Platform:       capability.PlatformGemini,
			Type:           capability.ProviderTypeOAuth,
			Status:         billing.StatusActive,
			Schedulable:    true,
			Priority:       2,
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	standbyTertiary := gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			Credentials:    map[string]any{"model_whitelist": []string{"*"}},
			LoadLocation:   time.LoadLocation,
			ID:             9013,
			Name:           "standby-tertiary",
			Platform:       capability.PlatformGemini,
			Type:           capability.ProviderTypeOAuth,
			Status:         billing.StatusActive,
			Schedulable:    true,
			Priority:       5,
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider:  &degradedPrimary,
		group:     group,
		providers: []gatewayprovider.ExecutionProvider{degradedPrimary, healthySecondary, standbyTertiary},
		pool:      []gatewayprovider.ExecutionProvider{degradedPrimary, healthySecondary, standbyTertiary},
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))
	stats := schedulercore.NewRuntimeStats(time.Now)
	for range 3 {
		stats.ReportForModel(9011, "gemini-2.5-pro", false, nil)
	}
	fastTTFT := 400
	stats.ReportForModel(9012, "gemini-2.5-pro", true, &fastTTFT)
	diagnostics.feedback = stats

	result, err := diagnostics.GetDetail(context.Background(), degradedPrimary.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID:        group.ID,
		RequestedModel: "gemini-2.5-pro",
	})
	require.NoError(t, err)
	require.NotNil(t, result.Detail)
	require.Equal(t, "degraded_probation", result.Detail.Score.PoolState)
	require.Equal(t, "degraded_probation", result.Detail.Score.SelectionMode)
	require.False(t, result.Detail.Score.InTopK)
	require.Equal(t, 1, result.Detail.CandidatePool.TopK)
	require.Len(t, result.Detail.CandidatePool.Candidates, 3)
	require.Equal(t, int64(9012), result.Detail.CandidatePool.Candidates[0].ID)
	require.Equal(t, "active", result.Detail.CandidatePool.Candidates[0].PoolState)
	require.True(t, result.Detail.CandidatePool.Candidates[0].InTopK)
	require.Equal(t, "standby_deferred", result.Detail.CandidatePool.Candidates[1].PoolState)
	require.Equal(t, "degraded_probation", result.Detail.CandidatePool.Candidates[2].PoolState)
}

// TestAdvancedSchedulerScoreDiagnosticService_ClaudeCodeOnlyProviderRemainsEligible
// evaluates static admin score diagnostics for a provider restricted to
// Claude Code Desktop clients without an inbound HTTP client context.
// Diagnostics must bypass request-time surface enforcement so the provider
// stays eligible rather than appearing blocked by runtime or protocol filters.
func TestAdvancedSchedulerScoreDiagnosticService_ClaudeCodeOnlyProviderRemainsEligible(t *testing.T) {
	group := &routing.Group{
		ID:               950,
		Name:             "mixed-anthropic",
		SchedulerType:    accessview.GroupSchedulerTypeAdvanced,
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages},
	}
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			ID:           9501,
			Name:         "desktop-only",
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeOAuth,
			Status:       billing.StatusActive,
			Schedulable:  true,
			Priority:     1,
			LoadLocation: time.LoadLocation,
			Credentials:  map[string]any{"model_whitelist": []string{"claude-sonnet-4-6"}},
			Extra: map[string]any{
				providercore.ClaudeCodeOnlyExtraKey:           true,
				providercore.ClaudeCodeAllowedClientsExtraKey: []string{"desktop"},
			},
			ProviderGroups: []providercore.GroupMembership{{GroupID: group.ID, Group: (*accessview.GroupConfig)(group)}},
		},
	}
	source := &advancedSchedulerDiagnosticSourceStub{
		provider:  target,
		group:     group,
		providers: []gatewayprovider.ExecutionProvider{*target},
		pool:      []gatewayprovider.ExecutionProvider{*target},
	}
	diagnostics := withDiagnosticParameters(newDiagnosticsForTest(source, nil))

	result, err := diagnostics.GetDetail(t.Context(), target.Record.ID, policy.AdvancedSchedulerScoreDiagnosticRequest{
		GroupID:        group.ID,
		RequestedModel: "claude-sonnet-4-6",
	})
	require.NoError(t, err)
	require.NotNil(t, result.Detail)
	require.True(t, result.Detail.Eligible)
	require.Empty(t, result.Detail.HardFilterReasons)
}

// TestDiagnosticPlatformFilterReasonReportsGrokModelQuotaBlock ensures
// diagnostics report grok_model_quota_block via the shared cooldown helper
// when a Grok provider's model quota block is active.
func TestDiagnosticPlatformFilterReasonReportsGrokModelQuotaBlock(t *testing.T) {
	now := time.Now()
	const providerID int64 = 88421
	target := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           providerID,
			Platform:     capability.PlatformGrok,
			Type:         capability.ProviderTypeOAuth,
			Status:       billing.StatusActive,
			Schedulable:  true,
			Concurrency:  1,
		},
	}
	group := &routing.Group{ID: 77, Status: billing.StatusActive, Hydrated: true}
	prepareSelectionFixtureProvider(t.Context(), target, &group.ID)
	canonical := gatewayprovider.ExecutionModelPolicy(target).CanonicalSchedulingModel("grok-4.1")
	providercore.StoreGrokModelQuotaBlock(providerID, canonical, now.Add(time.Minute), now)
	defer providercore.IsGrokModelQuotaBlocked(providerID, canonical, now.Add(2*time.Minute))

	diagnostics := &Diagnostics{}
	req := policy.AdvancedSchedulerScoreDiagnosticRequest{GroupID: group.ID, RequestedModel: "grok-4.1"}
	require.Equal(t, "grok_model_quota_block", diagnostics.diagnosticPlatformFilterReason(t.Context(), target, group, req, now))
	require.Empty(t, diagnostics.diagnosticPlatformFilterReason(t.Context(), target, group, req, now.Add(2*time.Minute)))
}

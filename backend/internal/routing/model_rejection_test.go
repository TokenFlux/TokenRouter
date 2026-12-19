package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// Rejection suggestions read provider rules lazily so ineligible candidates
// need no catalogue or support work. These tests cover callback ordering,
// group allowlists across all restriction stages, group mapping aliases,
// effort aggregation, effort-only fallback suggestions, and self-exclusion of
// rejected models.

// rejectionRulesProbe supplies eligibility and model results while recording
// rule reads.
type rejectionRulesProbe struct {
	// eligible supplies IsSchedulable and mixed supplies IsMixedSchedulingEnabled.
	// The call log identifies which callback was read so tests can distinguish
	// current eligibility from legacy policy access.
	//
	// eligible: provider scheduling eligibility. mixed: legacy mixed scheduling.
	eligible, mixed bool
	// configured supplies the candidate slice returned by the probe. Tests keep
	// its storage unchanged while suggestion filtering records its lazy reads.
	configured []string // shared configured candidate names
	allowed    bool     // configured model support result
	// supportedSet overrides allowed when populated so tests can vary support by
	// model name.
	supportedSet map[string]bool
	// upstreamByModel maps group-mapped candidates to outbound upstream names;
	// absent entries return the input model verbatim.
	upstreamByModel map[string]string
	// effortsByModel maps group-mapped candidates to canonical effort lists
	// returned by SupportedEfforts.
	effortsByModel map[string][]string
	// effortUpstreamByModel maps group-mapped model and effort pairs to explicit
	// upstream identities checked by allowUpstream in SupportedEfforts.
	effortUpstreamByModel map[string]map[string]string
	// calls receives every callback name in invocation order. Each probe requires
	// a nonnil pointer so the test can inspect shared evidence after rejection
	// resolution.
	calls *[]string
}

// IsSchedulable records the eligibility query and returns its configured flag.
func (r rejectionRulesProbe) IsSchedulable() bool {
	if r.calls != nil {
		*r.calls = append(*r.calls, "eligible")
	}
	return r.eligible
}

// IsMixedSchedulingEnabled records the legacy mixed flag query and returns its
// fixture value.
func (r rejectionRulesProbe) IsMixedSchedulingEnabled() bool {
	if r.calls != nil {
		*r.calls = append(*r.calls, "mixed")
	}
	return r.mixed
}

// GetConfiguredRequestModels records a configured-model query and returns its
// shared fixture slice. Tests keep the slice stable while using call order to
// detect eager suggestion reads.
func (r rejectionRulesProbe) GetConfiguredRequestModels() []string {
	if r.calls != nil {
		*r.calls = append(*r.calls, "configured")
	}
	return r.configured
}

// IsModelSupported records a support check and returns its configured result.
func (r rejectionRulesProbe) IsModelSupported(model string) bool {
	if r.calls != nil {
		*r.calls = append(*r.calls, "supports")
	}
	if r.supportedSet != nil {
		return r.supportedSet[model]
	}
	return r.allowed
}

// UpstreamModel records an outbound model lookup and returns the mapped name or
// the input model unchanged.
func (r rejectionRulesProbe) UpstreamModel(model string) string {
	if r.calls != nil {
		*r.calls = append(*r.calls, "upstream")
	}
	if mapped, ok := r.upstreamByModel[model]; ok {
		return mapped
	}
	return model
}

// SupportedEfforts records an effort-support query and filters matching efforts
// through allowUpstream using explicit effortUpstreamByModel entries when supplied.
func (r rejectionRulesProbe) SupportedEfforts(model string, allowUpstream func(string) bool) []string {
	if r.calls != nil {
		*r.calls = append(*r.calls, "efforts")
	}
	efforts := r.effortsByModel[model]
	if allowUpstream == nil || len(efforts) == 0 {
		return append([]string(nil), efforts...)
	}
	out := make([]string, 0, len(efforts))
	for _, effort := range efforts {
		upstream := r.effortUpstreamByModel[model][effort]
		if allowUpstream(upstream) {
			out = append(out, effort)
		}
	}
	return out
}

// TestModelRejectionPreservesLazyReadAndEmptyShape supplies ineligible,
// filtered, and blank-request cases to rejection helpers. Recorded calls must
// stay lazy, and configured candidates filtered to empty must retain an
// allocated result.
func TestModelRejectionPreservesLazyReadAndEmptyShape(t *testing.T) {
	t.Run("不读取不合资格提供商", func(t *testing.T) {
		var calls []string
		sources := []ModelRejectionSource{{Platform: "qoder", Rules: rejectionRulesProbe{calls: &calls}, Defaults: func(string) ([]string, error) { t.Fatal("不应读取默认目录"); return nil, nil }}}
		require.Nil(t, AvailableModelsForRejection(sources, "qoder", nil))
		require.Equal(t, []string{"eligible"}, calls)
	})
	t.Run("显式模型过滤为空仍为非nil", func(t *testing.T) {
		var calls []string
		sources := []ModelRejectionSource{{Platform: "qoder", Rules: rejectionRulesProbe{eligible: true, configured: []string{"blocked"}, calls: &calls}, Defaults: func(string) ([]string, error) { t.Fatal("不应读取默认目录"); return nil, nil }}}
		result := AvailableModelsForRejection(sources, "qoder", nil)
		require.NotNil(t, result)
		require.Empty(t, result)
		require.Equal(t, []string{"eligible", "configured", "supports"}, calls)
	})
	t.Run("空请求不读提供商规则", func(t *testing.T) {
		var calls []string
		require.NoError(t, NewGroupModelRejection("qoder", " ", []ModelRejectionSource{{Platform: "qoder", Rules: rejectionRulesProbe{calls: &calls}}}, GroupModelRejectionOptions{}))
		require.Empty(t, calls)
	})
}

// TestAvailableModelsForRejection_GroupPolicyStages verifies that requested,
// group_mapped, upstream, empty allowlists, and group model mappings filter
// rejection suggestions consistently with request admission.
func TestAvailableModelsForRejection_GroupPolicyStages(t *testing.T) {
	sources := []ModelRejectionSource{
		{
			Platform: "gemini",
			Rules: rejectionRulesProbe{
				eligible:   true,
				configured: []string{"gemini-4-carbon", "gemini-4-hydrogen-high", "gemini-4-neon"},
				supportedSet: map[string]bool{
					"gemini-4-carbon":        true,
					"gemini-4-hydrogen-high": true,
					"gemini-4-neon":          true,
					"provider-neon":          true,
				},
				upstreamByModel: map[string]string{
					"gemini-4-carbon":        "upstream-blocked",
					"gemini-4-hydrogen-high": "gemini-4-hydrogen-high",
					"provider-neon":          "upstream-allowed",
				},
			},
		},
	}

	t.Run("requested stage excludes unlisted suffixed models", func(t *testing.T) {
		policy := &GroupPolicyView{
			GroupRoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: BillingModelSourceRequested,
				AllowedModels:          []string{"gemini-4-carbon", "gemini-4-neon"},
			},
		}
		require.Equal(t, []string{"gemini-4-carbon", "gemini-4-neon"}, AvailableModelsForRejection(sources, "gemini", policy))
	})

	t.Run("group_mapped stage checks mapped target and admits mapping alias", func(t *testing.T) {
		policy := &GroupPolicyView{
			GroupRoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: BillingModelSourceGroupMapped,
				AllowedModels:          []string{"provider-neon"},
				ModelMapping:           map[string]string{"neon-alias": "provider-neon", "wild-*": "provider-neon"},
			},
		}
		require.Equal(t, []string{"neon-alias"}, AvailableModelsForRejection(sources, "gemini", policy))
	})

	t.Run("upstream stage filters by resolved upstream name", func(t *testing.T) {
		policy := &GroupPolicyView{
			GroupRoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: BillingModelSourceUpstream,
				AllowedModels:          []string{"upstream-allowed"},
				ModelMapping:           map[string]string{"neon-alias": "provider-neon"},
			},
		}
		require.Equal(t, []string{"neon-alias"}, AvailableModelsForRejection(sources, "gemini", policy))
	})

	t.Run("enabled empty allowlist returns empty", func(t *testing.T) {
		policy := &GroupPolicyView{
			GroupRoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: BillingModelSourceRequested,
				AllowedModels:          nil,
			},
		}
		result := AvailableModelsForRejection(sources, "gemini", policy)
		require.Empty(t, result)
	})
}

// TestNewGroupModelRejection_EffortsAndSelfExclusion verifies effort
// aggregation across eligible providers, upstream allowlist filtering on
// efforts, exclusion of the requested effort, and removal of the rejected model
// from AvailableModels.
func TestNewGroupModelRejection_EffortsAndSelfExclusion(t *testing.T) {
	sources := []ModelRejectionSource{
		{
			Platform: "gemini",
			Rules: rejectionRulesProbe{
				eligible:   true,
				configured: []string{"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon-high"},
				supportedSet: map[string]bool{
					"gemini-4-hydrogen":    true,
					"gemini-4-neon":        true,
					"gemini-4-carbon-high": true,
				},
				effortsByModel: map[string][]string{
					"gemini-4-hydrogen": {"high", "low", "medium", "xhigh"},
				},
				effortUpstreamByModel: map[string]map[string]string{
					"gemini-4-hydrogen": {
						"low":    "gemini-4-hydrogen-low",
						"medium": "gemini-4-hydrogen-medium",
						"high":   "gemini-4-hydrogen-high",
						"xhigh":  "blocked-xhigh",
					},
				},
			},
		},
		{
			Platform: "gemini",
			Rules: rejectionRulesProbe{
				eligible:   false,
				configured: []string{"gemini-4-argon"},
				supportedSet: map[string]bool{
					"gemini-4-argon": true,
				},
				effortsByModel: map[string][]string{
					"gemini-4-hydrogen": {"minimal"},
				},
			},
		},
	}

	policy := &GroupPolicyView{
		GroupRoutingPolicy: accessview.GroupRoutingPolicy{
			Enabled:                true,
			RestrictModels:         true,
			RestrictionModelSource: BillingModelSourceUpstream,
			AllowedModels:          []string{"gemini-4-neon", "gemini-4-hydrogen-low", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-high"},
		},
	}

	err := NewGroupModelRejection("gemini", "gemini-4-hydrogen", sources, GroupModelRejectionOptions{
		Policy:          policy,
		RoutingModel:    "gemini-4-hydrogen",
		RequestedEffort: "medium",
	})
	var modelErr *GroupModelUnsupportedError
	require.ErrorAs(t, err, &modelErr)
	require.Equal(t, "medium", modelErr.RequestedEffort)
	require.Equal(t, []string{"low", "high"}, modelErr.SupportedEfforts)
	require.Equal(t, []string{"gemini-4-neon"}, modelErr.AvailableModels)
	require.Empty(t, modelErr.AvailableModelsWithEffort)
	require.NotContains(t, modelErr.AvailableModels, "gemini-4-hydrogen")
}

// TestNewGroupModelRejection_TypoFallsBackToEffortOnlyModels verifies that a
// misspelled model on an effort-only pool falls back to whitelisted models that
// require reasoning effort instead of returning an empty suggestion list.
func TestNewGroupModelRejection_TypoFallsBackToEffortOnlyModels(t *testing.T) {
	sources := []ModelRejectionSource{
		{
			Platform: "gemini",
			Rules: rejectionRulesProbe{
				eligible: true,
				configured: []string{
					"gemini-4-carbon",
					"gemini-4-carbon-high",
					"gemini-4-hydrogen",
					"gemini-4-hydrogen-high",
				},
				supportedSet: map[string]bool{},
				effortsByModel: map[string][]string{
					"gemini-4-carbon":   {"low", "medium", "high"},
					"gemini-4-hydrogen": {"low", "medium", "high", "xhigh"},
				},
			},
		},
	}
	policy := &GroupPolicyView{
		GroupRoutingPolicy: accessview.GroupRoutingPolicy{
			Enabled:                true,
			RestrictModels:         true,
			RestrictionModelSource: BillingModelSourceRequested,
			AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen"},
		},
	}

	err := NewGroupModelRejection("gemini", "gemini-4-hydrogn", sources, GroupModelRejectionOptions{
		Policy:       policy,
		RoutingModel: "gemini-4-hydrogn",
	})
	var modelErr *GroupModelUnsupportedError
	require.ErrorAs(t, err, &modelErr)
	require.Empty(t, modelErr.SupportedEfforts)
	require.Empty(t, modelErr.AvailableModels)
	require.Equal(t, []string{"gemini-4-carbon", "gemini-4-hydrogen"}, modelErr.AvailableModelsWithEffort)
	require.Equal(
		t,
		`The current group does not support the requested model "gemini-4-hydrogn". Available models (require reasoning effort): gemini-4-carbon, gemini-4-hydrogen`,
		err.Error(),
	)
}

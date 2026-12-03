package routing

import (
	"sort"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// model_rejection.go builds concrete model suggestions and effort-support
// diagnostics from schedulable provider rules and group routing policy.
// A rejection message suggests concrete model names from schedulable providers
// in its requested platform while enforcing the group's routing mappings and
// model allowlist. Provider configuration supplies candidate names first, and an
// unconfigured provider can contribute its adapter's default list if that read
// succeeds.
//
// Suggestions are trimmed, mapped through group policy, filtered by the group
// allowlist at the configured stage and by provider support, deduplicated, and
// sorted; wildcard patterns are excluded because a message needs request names.
// NewGroupModelRejection collects alternative effort labels for the routing
// model (excluding the request's own effort), removes the rejected model from
// suggestions, and falls back to effort-requiring model suggestions when
// neither effort guidance nor direct alternatives are available.

// ModelRejectionRules supplies scheduling eligibility, configured model checks,
// outbound identity lookup, and effort-support diagnostics for rejection errors.
type ModelRejectionRules interface {
	// IsSchedulable reports whether this provider may contribute rejection
	// suggestions or effort diagnostics.
	IsSchedulable() bool
	// GetConfiguredRequestModels returns configured request names for this
	// provider's diagnostic scope. An empty list lets AvailableModelsForRejection
	// ask the optional defaults adapter for concrete candidates used in rejection
	// messages.
	GetConfiguredRequestModels() []string
	// IsModelSupported reports whether a group-mapped candidate passes this
	// provider's configured model rules under the active request context.
	IsModelSupported(string) bool
	// UpstreamModel returns the final outbound model name for a group-mapped
	// model under the active request context, or empty when unresolvable.
	UpstreamModel(string) string
	// SupportedEfforts returns canonical effort labels for which this provider
	// supports the supplied group-mapped model. When allowUpstream is non-nil,
	// efforts whose resolved upstream model fails allowUpstream are excluded.
	SupportedEfforts(model string, allowUpstream func(string) bool) []string
}

// ModelRejectionSource binds a provider's platform, rule reader, and optional
// defaults lookup.
type ModelRejectionSource struct {
	Platform string              // configured provider platform name
	Rules    ModelRejectionRules // required lazy model rules
	// Defaults supplies candidates when this provider has no configured request
	// models. Errors are ignored by suggestion building, leaving the provider with
	// no suggested names.
	Defaults func(string) ([]string, error)
}

// GroupModelRejectionOptions supplies optional group policy, post-mapping
// routing identity, and client reasoning effort when constructing a rejection.
type GroupModelRejectionOptions struct {
	Policy          *GroupPolicyView // optional group routing and allowlist rules
	RoutingModel    string           // post-group-mapping model for effort lookup
	RequestedEffort string           // client reasoning effort for error context
}

// NewGroupModelRejection constructs a group-model error with filtered
// suggestions and effort diagnostics for a nonempty request and provider slice.
// Blank requests or an empty slice return nil before reading provider rules.
func NewGroupModelRejection(platform, requested string, providers []ModelRejectionSource, opts GroupModelRejectionOptions) error {
	requested = strings.TrimSpace(requested)
	if requested == "" || len(providers) == 0 {
		return nil
	}
	routingModel := strings.TrimSpace(opts.RoutingModel)
	if routingModel == "" {
		routingModel = resolveGroupModelForRejection(opts.Policy, requested)
	}
	requestedEffort := protocol.NormalizeReasoningEffort(opts.RequestedEffort)
	allowUpstream := upstreamAllowPredicateForRejection(opts.Policy)

	var rawSupportedEfforts []string
	for i := range providers {
		value := &providers[i]
		if !value.Rules.IsSchedulable() || !matchesRejectionPlatform(value, platform) {
			continue
		}
		rawSupportedEfforts = append(rawSupportedEfforts, value.Rules.SupportedEfforts(routingModel, allowUpstream)...)
	}
	supportedEfforts := normalizeSupportedEffortsForError(rawSupportedEfforts, requestedEffort)
	availableModels := excludeRejectedModels(
		AvailableModelsForRejection(providers, platform, opts.Policy),
		requested,
		routingModel,
	)
	var availableModelsWithEffort []string
	if len(availableModels) == 0 && len(supportedEfforts) == 0 {
		// When an unknown or misspelled model has no direct alternatives under the
		// current effort, fall back to models reachable with a reasoning effort.
		availableModelsWithEffort = excludeRejectedModels(
			effortOnlyModelsForRejection(providers, platform, opts.Policy, allowUpstream),
			requested,
			routingModel,
		)
	}
	return &GroupModelUnsupportedError{
		Platform:                  platform,
		RequestedModel:            requested,
		RequestedEffort:           requestedEffort,
		SupportedEfforts:          supportedEfforts,
		AvailableModels:           availableModels,
		AvailableModelsWithEffort: availableModelsWithEffort,
	}
}

// AvailableModelsForRejection returns sorted concrete suggestions from eligible
// providers matching the optional platform and group policy. Candidate lists and
// support checks are read lazily after scheduling and platform filters pass.
//
// An unconfigured provider can use its defaults callback, and callback failures
// contribute no suggestions. Blank names, wildcard patterns, group-restricted
// models, and unsupported models are excluded. If no concrete name remains,
// configured candidate presence still distinguishes an allocated empty result
// from nil when every contributing provider was unconfigured.
func AvailableModelsForRejection(providers []ModelRejectionSource, platform string, policy *GroupPolicyView) []string {
	upstreamRestricted := policy != nil && policy.RestrictModels && policy.RestrictionSource() == BillingModelSourceUpstream
	return collectRejectionModels(providers, platform, policy, func(rules ModelRejectionRules, groupMapped string) bool {
		if !rules.IsModelSupported(groupMapped) {
			return false
		}
		if upstreamRestricted {
			upstream := strings.TrimSpace(rules.UpstreamModel(groupMapped))
			if upstream == "" || policy.IsModelRestricted(upstream) {
				return false
			}
		}
		return true
	})
}

// effortOnlyModelsForRejection returns sorted concrete suggestions that become
// eligible when paired with at least one supported reasoning effort under the
// group's allowlist and optional upstream predicate.
func effortOnlyModelsForRejection(providers []ModelRejectionSource, platform string, policy *GroupPolicyView, allowUpstream func(string) bool) []string {
	return collectRejectionModels(providers, platform, policy, func(rules ModelRejectionRules, groupMapped string) bool {
		return len(rules.SupportedEfforts(groupMapped, allowUpstream)) > 0
	})
}

// collectRejectionModels gathers concrete candidates across eligible providers
// and group mapping keys, applies non-upstream group allowlist checks, and
// retains candidates accepted by supports.
func collectRejectionModels(providers []ModelRejectionSource, platform string, policy *GroupPolicyView, supports func(ModelRejectionRules, string) bool) []string {
	modelSet := make(map[string]struct{})
	hasConfiguredModels := false
	mappingKeys := policyMappingKeysForRejection(policy)

	for i := range providers {
		value := &providers[i]
		if !value.Rules.IsSchedulable() || !matchesRejectionPlatform(value, platform) {
			continue
		}
		admitCandidate := func(raw string) {
			model := strings.TrimSpace(raw)
			if model == "" || strings.Contains(model, "*") {
				return
			}
			groupMapped := resolveGroupModelForRejection(policy, model)
			if policy != nil && policy.RestrictModels && policy.RestrictionSource() != BillingModelSourceUpstream {
				if policy.IsModelRestricted(ModelForRestriction(policy.RestrictionSource(), model, groupMapped)) {
					return
				}
			}
			if !supports(value.Rules, groupMapped) {
				return
			}
			modelSet[model] = struct{}{}
		}

		requestModels := value.Rules.GetConfiguredRequestModels()
		// Default candidates are read only for an unconfigured eligible provider. A
		// configured list that filters to empty still records administrator-supplied
		// scope.
		if len(requestModels) == 0 {
			if value.Defaults != nil {
				defaultModels, err := value.Defaults(value.Platform)
				if err == nil {
					for _, model := range defaultModels {
						admitCandidate(model)
					}
				}
			}
		} else {
			hasConfiguredModels = true
			for _, model := range requestModels {
				admitCandidate(model)
			}
		}
		for _, alias := range mappingKeys {
			admitCandidate(alias)
		}
	}
	if len(modelSet) == 0 && !hasConfiguredModels {
		return nil
	}
	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}

// upstreamAllowPredicateForRejection builds an upstream allowlist predicate
// when policy restricts models at the upstream stage, or returns nil otherwise.
func upstreamAllowPredicateForRejection(policy *GroupPolicyView) func(string) bool {
	if policy == nil || !policy.RestrictModels || policy.RestrictionSource() != BillingModelSourceUpstream {
		return nil
	}
	return func(upstream string) bool {
		upstream = strings.TrimSpace(upstream)
		return upstream != "" && !policy.IsModelRestricted(upstream)
	}
}

// policyMappingKeysForRejection returns concrete non-wildcard source keys from
// a group policy's ModelMapping in sorted order.
func policyMappingKeysForRejection(policy *GroupPolicyView) []string {
	if policy == nil || len(policy.ModelMapping) == 0 {
		return nil
	}
	keys := make([]string, 0, len(policy.ModelMapping))
	for source := range policy.ModelMapping {
		trimmed := strings.TrimSpace(source)
		if trimmed == "" || strings.Contains(trimmed, "*") {
			continue
		}
		keys = append(keys, trimmed)
	}
	sort.Strings(keys)
	return keys
}

// resolveGroupModelForRejection maps a candidate through group policy, falling
// back to the candidate when policy is nil or the mapped target is blank.
func resolveGroupModelForRejection(policy *GroupPolicyView, model string) string {
	if policy == nil {
		return model
	}
	if mapped := strings.TrimSpace(policy.ResolveModel(model)); mapped != "" {
		return mapped
	}
	return model
}

// excludeRejectedModels removes models matching requested or routingModel
// case-insensitively so an error never suggests the model it just rejected.
func excludeRejectedModels(models []string, requested, routingModel string) []string {
	if len(models) == 0 {
		return models
	}
	out := make([]string, 0, len(models))
	for _, model := range models {
		if strings.EqualFold(model, requested) || (routingModel != "" && strings.EqualFold(model, routingModel)) {
			continue
		}
		out = append(out, model)
	}
	return out
}

// matchesRejectionPlatform reports whether a source satisfies the optional
// platform filter.
func matchesRejectionPlatform(value *ModelRejectionSource, platform string) bool {
	return platform == "" || value.Platform == platform
}

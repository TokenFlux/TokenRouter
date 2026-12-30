package routing

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// requestable.go resolves configured model candidates into requestable routes
// and public pricing identities.
// A visible request model is a finite configured candidate that survives group
// policy and provider execution rules. Saved model lists, concrete mapping
// names, and adapter-enumerated names supply candidates; metadata catalogue
// size does not expand a wildcard into new request identities.
//
// One query prepares group policy, billing source, and copied provider protocol
// selections before checking names. Each retained name keeps its group-mapped
// identity, permitted client protocols, and eligible upstream routes separate.
// A protocol is marked native only when every provider contributing that
// protocol uses it directly. Upstream-based public pricing needs one common
// identity; conflicting final names are marked ambiguous so display callers can
// report unknown pricing rather than choose a provider arbitrarily.

// CatalogueModel retains the wire identity and any provider effort branches
// that reach it. An unrestricted provider leaves Scope nil.
type CatalogueModel struct {
	ID    string                // final upstream model
	Scope *CatalogueEffortScope // optional routing constraints
}

// CatalogueEffortScope separates the ordinary route from effort-specific
// overrides. Overrides includes blocked branches so their efforts cannot
// silently reselect the ordinary model after eligibility filtering.
type CatalogueEffortScope struct {
	Overrides []string // all matching effort rules
	Matched   []string // permitted overrides selecting this target
	Ordinary  bool     // target also reachable without an override
	Strip     bool     // matched overrides consume the effort before encoding
}

// RequestableRoute binds a qualified target to its own provider branches.
// Two providers can expose the same target under different effort rules.
type RequestableRoute struct {
	Target  modelrules.Target     // final credential, protocol and model identity
	Efforts *CatalogueEffortScope // nil when all effort choices reach this target
}

// RequestableModel records an eligible client identity, its execution routes,
// and its public pricing identity.
type RequestableModel struct {
	Routes         []RequestableRoute    `json:"-"` // routes surviving static admission
	UpstreamModels []string              // eligible final upstream names
	Protocols      []protocol.ProtocolID // supported client entry protocols
	// NativeProtocols contains a client protocol when every provider contributing
	// that protocol executes it directly. A converted contributing route removes
	// that marker while Protocols still includes the entry.
	NativeProtocols  []protocol.ProtocolID
	ID               string // client request model identity
	GroupMappedModel string `json:"-"` // effort policy scope, before provider mapping
	// PricingModel follows the group's billing source. Upstream billing leaves it
	// empty when eligible final names disagree, with PricingAmbiguous recording
	// that display decision.
	PricingModel     string
	PricingAmbiguous bool // conflicting upstream pricing identities
}

// RequestableModelsResult contains resolved group models and evidence about
// restriction or configured candidates.
type RequestableModelsResult struct {
	// Err reports failed attribute or policy loading. Callers return this error
	// instead of presenting a partially resolved set of model capabilities.
	Err    error
	Models []RequestableModel // resolved client model catalogue
	// Restricted records configured group model restriction or a failed
	// lookup/cancelled resolution. Callers use it to distinguish an empty blocked
	// result from an unconfigured catalogue.
	Restricted bool
	// HadExplicitProviderModels records nonempty supplied base lists or provider
	// configured lists after platform filtering. Candidates contributed only by
	// group policy or mapping enumeration do not independently set it.
	HadExplicitProviderModels bool
}

// CatalogueRules provides prepared provider model configuration and eligibility
// checks for a query.
type CatalogueRules interface {
	// ConfiguredModels returns request candidates supplied by the provider's
	// prepared model rules. Callers keep the underlying provider configuration
	// stable while one query reuses those rules and route checks.
	ConfiguredModels() []string
	// Mapping returns the prepared provider source-to-target model table for
	// candidate enumeration. Concrete mapping sources can become request IDs;
	// wildcard patterns constrain matching and remain outside the displayed
	// candidate list.
	Mapping() map[string]string
	// Supports reports whether a group-mapped request name passes the provider's
	// prepared model eligibility. The implementation supplies platform and
	// authentication rules while the resolver separately applies group
	// restrictions and protocols.
	Supports(context.Context, string) bool
	// AttributeTarget supplies the mapped identity used for protocol-specific metadata.
	AttributeTarget(requested, model string, source, target protocol.ProtocolID) modelrules.Target
	// UpstreamVariants preserves branch constraints for route projection.
	UpstreamVariants(context.Context, string) []CatalogueModel
}

// CatalogueProvider combines copied candidate fields with prepared rules for a
// stable provider query. Rule adapters can retain the original provider record,
// so callers keep its configuration unchanged during resolution.
type CatalogueProvider struct {
	provider.ProviderSnapshot // captured provider candidate fields
	// GroupIDs and ProviderGroupIDs retain the provider's two membership forms for
	// catalogue readers and prefetch filtering. Resolver methods assume supplied
	// providers have already been scoped by their caller.
	GroupIDs         []int64                          // direct provider membership identifiers
	ProviderGroupIDs []int64                          // relationship-derived membership identifiers
	OAuth            bool                             // OAuth or setup-token credentials
	PrivacySet       bool                             // platform-specific privacy setting
	Clients          capability.ClaudeCodeRestriction // provider client restrictions
	Passthrough      bool                             // provider passthrough mode hint
	// Rules is the required prepared model-rule implementation for this provider.
	// Its adapter can retain the original record, so callers keep that
	// configuration stable while querying it.
	Rules CatalogueRules // prepared provider model rules
}

// CataloguePolicies supplies one query's group model policy and independent
// billing configuration.
type CataloguePolicies interface {
	// GetGroupPolicy returns the group's copied routing and protocol policy, or
	// nil when no readable policy exists. Read failures stop candidate preparation
	// so an unavailable restriction cannot admit a model.
	GetGroupPolicy(context.Context, int64) (*GroupPolicyView, error)
	// GetBillingModelSourceForGroup returns the group's scalar billing model
	// source without cloning full pricing cards. Absence or read failure leaves
	// preparation's default billing source; model permission remains governed by
	// the group policy.
	GetBillingModelSourceForGroup(context.Context, int64) (string, error)
}

// RequestableResolver checks finite configured names against one prepared group
// and provider query.
// @project-doc docs/interfaces/model_catalog_and_marketplace.md#model_catalog_resolution
type RequestableResolver struct {
	Attributes    *ModelAttributeService // shared route attribute resolver
	GroupPolicies CataloguePolicies      // optional group policy reader
	Warn          func(string, ...any)   // optional policy read warning
}

// preparedProviderProtocols retains model-independent protocol routes for one
// provider within a prepared catalogue query.
type preparedProviderProtocols struct {
	// excluded marks providers rejected before candidate-model inspection by
	// account requirements or an empty client/protocol intersection.
	excluded bool
	routes   []catalogueRoute // protocol choices prior to model capability checks
}

// catalogueRoute binds each entry to one possible executable protocol.
// GenerateContent can correspond to distinct text, generate and edit routes.
type catalogueRoute struct {
	source protocol.ProtocolID // allowed client entry
	target protocol.ProtocolID // supported upstream wire protocol
}

// requestableQuery retains the inputs and initial result shared by one group
// catalogue resolution.
type requestableQuery struct {
	attributes     *ModelAttributeSession      // query-local catalog and profile snapshot
	groupID        int64                       // selected attribute configuration group
	preview        bool                        // defer capability filtering to preview draft
	err            error                       // first attribute resolution failure
	providers      []CatalogueProvider         // platform-filtered stable query providers
	providerRoutes []preparedProviderProtocols // precomputed model-independent provider routes
	policy         *GroupPolicyView            // captured group request policy
	billingSource  string                      // chosen public billing stage
	candidates     []string                    // finite ordered concrete identities
	result         RequestableModelsResult     // initial query restriction evidence
}

// Select reports whether the target serves this effort and the effort seen
// by its encoder. An empty effort selects the ordinary route.
func (s *CatalogueEffortScope) Select(effort string) (string, bool) {
	if s == nil {
		return effort, true
	}
	if !slices.Contains(s.Overrides, effort) {
		return effort, s.Ordinary
	}
	if !slices.Contains(s.Matched, effort) {
		return "", false
	}
	if s.Strip {
		return "", true
	}
	return effort, true
}

// reachable excludes override-only targets that group policy can never
// select. Ordinary requests bypass policy when no effort was supplied.
func (s *CatalogueEffortScope) reachable(policy ReasoningEffortPolicy, model string) bool {
	if s == nil || s.Ordinary {
		return true
	}
	for _, requested := range protocol.AllReasoningEfforts() {
		effort, err := policy.Resolve(model, requested)
		if err == nil && slices.Contains(s.Matched, effort) {
			return true
		}
	}
	return false
}

// ResolveWithProviders returns the eligible catalogue from finite configured
// candidates and the supplied provider pool. Callers scope that pool to the
// authorized group and keep its borrowed rules stable until resolution ends.
// Use an empty platform for a mixed pool or an already trimmed platform for a
// forced query.
//
// Preparation fixes policy, billing source, and protocol selections for the
// query, and results retain candidate order. Cancellation observed before a
// candidate returns Restricted true and discards accumulated models; a
// cancellation after the final check can leave the accumulated result
// available.
func (s *RequestableResolver) ResolveWithProviders(ctx context.Context, groupID *int64, platform string, baseModels []string, providers []CatalogueProvider) RequestableModelsResult {
	return s.resolvePrepared(ctx, s.prepare(ctx, groupID, platform, baseModels, providers))
}

// ResolveWithGroupPolicy resolves the supplied provider pool using an already
// constructed group policy view so callers holding loaded Group records avoid a
// redundant repository read. Nil policy falls back to GetGroupPolicy lookup.
func (s *RequestableResolver) ResolveWithGroupPolicy(ctx context.Context, groupID *int64, policy *GroupPolicyView, platform string, baseModels []string, providers []CatalogueProvider) RequestableModelsResult {
	return s.resolvePrepared(ctx, s.prepareWithPolicy(ctx, groupID, policy, policy != nil, platform, baseModels, providers))
}

// resolvePrepared evaluates every prepared candidate model in order against q
// and aborts partial output on context cancellation or attribute errors.
func (s *RequestableResolver) resolvePrepared(ctx context.Context, query requestableQuery) RequestableModelsResult {
	result := query.result
	for _, requestedModel := range query.candidates {
		if ctx.Err() != nil {
			// A cancelled catalogue exposes incomplete eligibility evidence. Discard
			// accumulated models so display consumers do not publish a partial visible
			// catalogue.
			return RequestableModelsResult{Restricted: true}
		}
		if resolved, ok := query.resolve(ctx, requestedModel); ok {
			result.Models = append(result.Models, resolved)
		}
	}
	if query.err != nil {
		return RequestableModelsResult{Restricted: true, Err: query.err}
	}
	return result
}

// ResolveSelectedWithProviders resolves selected names that are exact members
// of the prepared candidate set, retaining selection order and skipping
// repetitions. Names are compared as supplied, so alternate casing or outer
// whitespace cannot introduce another spelling of a prepared candidate.
//
// Callers scope providers to the authorized group and keep borrowed rules
// stable for the query. Platform is empty for a mixed pool or already trimmed
// for a forced query. Cancellation observed before a selected name discards
// accumulated results and returns Restricted true; cancellation after the
// final check can leave the accumulated result available.
func (s *RequestableResolver) ResolveSelectedWithProviders(ctx context.Context, groupID *int64, platform string, selected []string, providers []CatalogueProvider) RequestableModelsResult {
	query := s.prepare(ctx, groupID, platform, nil, providers)
	result := query.result
	seen := make(map[string]bool, len(selected))
	for _, model := range selected {
		if ctx.Err() != nil {
			// Cancellation prevents completing the selected-name checks. Return an empty
			// restricted result so callers do not expose only the completed subset.
			return RequestableModelsResult{Restricted: true}
		}
		// Selection validates saved candidate identities; a requested wildcard or
		// undeclared name cannot expand the finite provider configuration into
		// additional entries.
		if seen[model] || !slices.Contains(query.candidates, model) {
			continue
		}
		seen[model] = true
		if resolved, ok := query.resolve(ctx, model); ok {
			result.Models = append(result.Models, resolved)
		}
	}
	if query.err != nil {
		return RequestableModelsResult{Restricted: true, Err: query.err}
	}
	return result
}

// prepare captures query policy, pricing source, finite candidates, and
// provider protocols after optional platform filtering. No providers produces
// an empty query before policy reads, while failed group policy reads return a
// restricted result with no candidates.
//
// A group query defaults billing identity to group-mapped once policy lookup
// succeeds; an available pricing setting can choose another source. Pricing
// read errors retain that default because catalogue permission uses the
// independent group policy. Protocol selections are copied per provider and
// reused, while model rule adapters and provider records remain borrowed for
// the query.
func (s *RequestableResolver) prepare(ctx context.Context, groupID *int64, platform string, baseModels []string, providers []CatalogueProvider) requestableQuery {
	return s.prepareWithPolicy(ctx, groupID, nil, false, platform, baseModels, providers)
}

// prepareWithPolicy prepares one catalogue query using either a caller-supplied
// policy view or GetGroupPolicy, then precomputes model-independent provider
// protocol routes once before candidate checks run.
func (s *RequestableResolver) prepareWithPolicy(
	ctx context.Context,
	groupID *int64,
	suppliedPolicy *GroupPolicyView,
	hasSuppliedPolicy bool,
	platform string,
	baseModels []string,
	providers []CatalogueProvider,
) requestableQuery {
	providers = filterRequestableModelProviders(providers, platform)
	query := requestableQuery{providers: providers, billingSource: BillingModelSourceRequested}
	query.attributes = ModelAttributesFromContext(ctx)
	if query.attributes == nil {
		query.attributes = s.Attributes.NewSession()
	}
	if groupID != nil {
		query.groupID = *groupID
	}
	if len(providers) == 0 {
		return query
	}
	currentModels := ConfiguredRequestModelsFromProviders(providers, platform)
	query.result.HadExplicitProviderModels = len(baseModels) > 0 || len(currentModels) > 0
	if groupID != nil && (s.GroupPolicies != nil || hasSuppliedPolicy) {
		policy := suppliedPolicy
		if !hasSuppliedPolicy && s.GroupPolicies != nil {
			var err error
			policy, err = s.GroupPolicies.GetGroupPolicy(ctx, *groupID)
			if err != nil {
				// A missing policy read can hide a model restriction. Stop candidate
				// preparation and mark it restricted so listing cannot widen permissions on
				// failure.
				if s.Warn != nil {
					s.Warn("failed to load group policy for requestable model resolution", "group_id", *groupID, "platform", platform, "error", err)
				}
				query.result.Restricted = true
				query.err = err
				return query
			}
		}
		query.policy = policy
		query.billingSource = BillingModelSourceGroupMapped
		if s.GroupPolicies != nil {
			if source, err := s.GroupPolicies.GetBillingModelSourceForGroup(ctx, *groupID); err == nil && source != "" {
				query.billingSource = source
			}
		}
	}
	query.result.Restricted = query.policy != nil && query.policy.RestrictModels
	query.providerRoutes = prepareProviderProtocols(providers, query.policy)
	configured := make([]string, 0, len(baseModels)+len(currentModels))
	configured = append(configured, baseModels...)
	configured = append(configured, currentModels...)
	query.candidates = mergeRequestableModelCandidates(configured, providers, query.policy)
	return query
}

// prepareProviderProtocols precomputes account admission and protocol route
// mappings once per provider when ModelProtocols is nil so candidate-model
// iteration avoids repeated protocol resolution and map allocations.
func prepareProviderProtocols(providers []CatalogueProvider, policy *GroupPolicyView) []preparedProviderProtocols {
	routes := make([]preparedProviderProtocols, len(providers))
	if policy == nil {
		return routes
	}
	for i := range providers {
		provider := &providers[i]
		if policy.Accounts.Rejection(provider.OAuth, provider.PrivacySet) != "" {
			routes[i].excluded = true
			continue
		}
		if policy.AllowedProtocols == nil || provider.ModelProtocols != nil {
			continue
		}
		routes[i].routes = catalogueRoutes(provider.Protocols(), policy, provider.Clients)
		routes[i].excluded = len(routes[i].routes) == 0
	}
	return routes
}

// catalogueRoutes enumerates possible routes before final model resolution.
// Native GenerateContent serves every intent through the same protocol. A
// hosted OAuth image tool shares the text route's Responses wire identity.
func catalogueRoutes(provider capability.ProviderProtocols, policy *GroupPolicyView, clients capability.ClaudeCodeRestriction) []catalogueRoute {
	var routes []catalogueRoute
	for _, source := range policy.AllowedProtocols {
		if !policy.Clients.Intersects(clients, source) {
			continue
		}
		target, ok := capability.ResolveRoute(provider, source, policy.ProtocolFallbacks)
		if ok {
			routes = append(routes, catalogueRoute{source: source, target: target})
		}
		if source != protocol.ProtocolGeminiGenerateContent || target == source {
			continue
		}
		for _, edit := range []bool{false, true} {
			intent := protocol.ImageIntent{Explicit: true, Edit: edit, Count: 1}
			image, supported := capability.ResolveRouteForIntent(provider, source, policy.ProtocolFallbacks, intent)
			if !supported {
				continue
			}
			candidate := catalogueRoute{source: source, target: image}
			if !slices.Contains(routes, candidate) {
				routes = append(routes, candidate)
			}
		}
	}
	return routes
}

// ConfiguredRequestModelsFromProviders returns sorted distinct names supplied
// by same-platform provider rules. It retains each supplied spelling, returns
// nil when all lists are empty, and leaves name trimming and wildcard exclusion
// to later candidate merging. The platform comparison uses the supplied string
// exactly, so callers trim a forced platform before collecting names.
func ConfiguredRequestModelsFromProviders(providers []CatalogueProvider, platform string) []string {
	modelSet := make(map[string]struct{})
	hasConfiguredModels := false
	for i := range providers {
		provider := &providers[i]
		if platform != "" && provider.Platform != platform {
			continue
		}
		requestModels := provider.Rules.ConfiguredModels()
		if len(requestModels) == 0 {
			continue
		}
		hasConfiguredModels = true
		for _, model := range requestModels {
			modelSet[model] = struct{}{}
		}
	}
	if !hasConfiguredModels {
		return nil
	}
	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}

// filterRequestableModelProviders trims the optional platform and retains
// matching provider values. A blank platform returns the supplied slice
// directly; a filter allocates a new slice whose rule adapters remain shared.
func filterRequestableModelProviders(providers []CatalogueProvider, platform string) []CatalogueProvider {
	platform = strings.TrimSpace(platform)
	if platform == "" {
		return providers
	}
	filtered := make([]CatalogueProvider, 0, len(providers))
	for i := range providers {
		if matchesCataloguePlatform(&providers[i], platform) {
			filtered = append(filtered, providers[i])
		}
	}
	return filtered
}

// mergeRequestableModelCandidates gathers concrete request identities in stable
// source order from base names, group policy, and provider mapping sources.
// Names are trimmed, wildcard-bearing names are excluded, and case-folded
// duplicates retain the first supplied spelling.
//
// Group mapping sources and concrete targets both contribute, allowing a target
// to be validated even when a wildcard source cannot be enumerated. Provider
// mapping sources are sorted before addition; provider rules supply other
// configured targets through the base list. The resulting finite list defines
// which selected models later qualify for eligibility checks.
func mergeRequestableModelCandidates(baseModels []string, providers []CatalogueProvider, policy *GroupPolicyView) []string {
	candidates := make([]string, 0, len(baseModels)+16)
	seen := make(map[string]struct{}, len(baseModels)+16)
	appendModels := func(models ...string) {
		for _, model := range models {
			model = strings.TrimSpace(model)
			if model == "" || strings.Contains(model, "*") {
				continue
			}
			key := strings.ToLower(model)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			candidates = append(candidates, model)
		}
	}

	appendModels(baseModels...)
	if policy != nil {
		appendModels(policy.AllowedModels...)
		appendModels(policy.ModelsList...)
		if mapping := policy.ModelMapping; len(mapping) > 0 {
			sources := sortedModelMappingSources(mapping)
			appendModels(sources...)
			// Wildcard sources cannot be enumerated, but concrete group targets can
			// still pass request eligibility. Include them so configured redirects can
			// offer usable names.
			for _, source := range sources {
				appendModels(mapping[source])
			}
		}
	}

	for i := range providers {
		appendModels(sortedModelMappingSources(providers[i].Rules.Mapping())...)
	}

	return candidates
}

// sortedModelMappingSources returns mapping keys ordered by lowercase spelling,
// then original spelling for ties. Empty maps return nil; the map stays
// unchanged and target values do not influence ordering.
func sortedModelMappingSources(mapping map[string]string) []string {
	if len(mapping) == 0 {
		return nil
	}
	models := make([]string, 0, len(mapping))
	for model := range mapping {
		models = append(models, model)
	}
	sort.Slice(models, func(i, j int) bool {
		left := strings.ToLower(models[i])
		right := strings.ToLower(models[j])
		if left != right {
			return left < right
		}
		return models[i] < models[j]
	})
	return models
}

// resolve checks one request name through group mapping, protocol routes,
// provider support, and the configured restriction stage. It retains eligible
// upstream identities and full attribute targets only when at least one
// provider contributes an allowed result.
//
// A nonnil AllowedProtocols selection gates each candidate; an empty selection
// excludes it, while absent policy protocols retain configured identity
// resolution. Each concrete protocol route then resolves its final attributes
// before contributing output capability, pricing identity, and native status. Native status is combined across all providers contributing each
// client protocol, so one converted route removes that protocol's native
// marker. Billing source chooses requested, group-mapped, or a unique
// case-insensitive upstream identity; differing upstream identities set pricing
// ambiguity.
func (q *requestableQuery) resolve(ctx context.Context, requestedModel string) (RequestableModel, bool) {
	policy, providers, billingSource := q.policy, q.providers, q.billingSource
	groupMappedModel := requestedModel
	// A blank mapping supplies no usable identity. Retain the requested name so
	// downstream model support and price-source checks still evaluate a concrete
	// candidate.
	resolvedMapping := policy.LookupModel(requestedModel)
	if resolvedMapping.Conflict {
		return RequestableModel{}, false
	}
	if mapped := strings.TrimSpace(resolvedMapping.Target); mapped != "" {
		groupMappedModel = mapped
	}

	if policy != nil && policy.RestrictModels && policy.RestrictionSource() != BillingModelSourceUpstream {
		pricingModel := ModelForRestriction(policy.RestrictionSource(), requestedModel, groupMappedModel)
		if policy.IsModelRestricted(pricingModel) {
			return RequestableModel{}, false
		}
	}

	upstreamModels := make([]string, 0, len(providers))
	var admitted []RequestableRoute
	var protocols []protocol.ProtocolID
	// Each client entry combines all contributing provider routes. One converted
	// route clears its native marker so display consumers do not infer universal
	// native execution.
	nativeByProtocol := map[protocol.ProtocolID]bool{}
	for i := range providers {
		provider := &providers[i]
		prepared := q.providerRoutes[i]
		if prepared.excluded {
			continue
		}
		if !provider.Rules.Supports(ctx, groupMappedModel) {
			continue
		}
		for _, variant := range provider.Rules.UpstreamVariants(ctx, groupMappedModel) {
			if policy != nil && !variant.Scope.reachable(policy.EffortPolicy, groupMappedModel) {
				continue
			}
			upstreamModel := variant.ID
			if policy != nil && policy.RestrictModels && policy.RestrictionSource() == BillingModelSourceUpstream && policy.IsModelRestricted(upstreamModel) {
				continue
			}
			routes := prepared.routes
			if policy != nil && policy.AllowedProtocols != nil && provider.ModelProtocols != nil {
				routes = catalogueRoutes(provider.ProtocolsForModel(upstreamModel), policy, provider.Clients)
				if len(routes) == 0 {
					continue
				}
			}
			if len(routes) == 0 {
				routes = []catalogueRoute{{}}
			}
			contributed := false
			for _, route := range routes {
				source := route.source
				target := provider.Rules.AttributeTarget(groupMappedModel, upstreamModel, source, route.target)
				if !q.preview {
					resolution, err := q.attributes.readRoute(ctx, q.groupID, target, target.Key())
					if err != nil {
						q.err = err
						return RequestableModel{}, false
					}
					if !modelSupportsClientProtocol(target, resolution.Attributes) {
						continue
					}
				}
				admitted = append(admitted, RequestableRoute{Target: target, Efforts: variant.Scope})
				contributed = true
				if source == "" {
					continue
				}
				native := source == route.target
				if previous, seen := nativeByProtocol[source]; seen {
					nativeByProtocol[source] = previous && native
				} else {
					nativeByProtocol[source] = native
					protocols = append(protocols, source)
				}
			}
			if contributed {
				upstreamModels = append(upstreamModels, upstreamModel)
			}
		}
	}
	if len(upstreamModels) == 0 {
		return RequestableModel{}, false
	}

	var nativeProtocols []protocol.ProtocolID
	for _, source := range protocols {
		if nativeByProtocol[source] {
			nativeProtocols = append(nativeProtocols, source)
		}
	}
	slices.Sort(upstreamModels)
	resolved := RequestableModel{
		ID:               requestedModel,
		GroupMappedModel: groupMappedModel,
		Protocols:        protocols,
		NativeProtocols:  nativeProtocols,
		UpstreamModels:   slices.Compact(upstreamModels),
		Routes:           admitted,
	}
	switch billingSource {
	case BillingModelSourceRequested:
		resolved.PricingModel = requestedModel
	case BillingModelSourceUpstream:
		resolved.PricingModel, resolved.PricingAmbiguous = uniquePricingModel(upstreamModels)
	default:
		resolved.PricingModel = groupMappedModel
	}
	return resolved, true
}

// uniquePricingModel returns one upstream pricing identity when every populated
// name agrees after trimming and case folding. The first nonblank spelling is
// retained so display consumers receive an existing complete identity.
//
// Two eligible routes with distinct normalized names cannot select one public
// upstream price, so the result is empty with ambiguity true. Repeated or
// differently cased spellings of the same name remain unambiguous. A list
// containing no populated name returns empty with false, letting callers
// distinguish missing identity from conflicting routes.
func uniquePricingModel(models []string) (string, bool) {
	var selected string
	selectedKey := ""
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		key := strings.ToLower(model)
		if selectedKey == "" {
			selected = model
			selectedKey = key
			continue
		}
		if key != selectedKey {
			return "", true
		}
	}
	return selected, false
}

// RequestableModelIDs returns client IDs in resolution order using new slice
// storage. Empty input produces an allocated empty list, retaining a
// ready-to-serialize result for catalogue consumers.
func RequestableModelIDs(models []RequestableModel) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

// matchesCataloguePlatform reports whether a provider satisfies the optional
// exact platform filter.
func matchesCataloguePlatform(provider *CatalogueProvider, platform string) bool {
	return platform == "" || provider.Platform == platform
}

// modelSupportsClientProtocol checks modelcatalog operation and modality
// declarations against the selected client protocol. Specialized media,
// embedding, audio, and video entries require positive catalog evidence;
// unknown ordinary text models remain requestable on text protocols, while
// unrecognized protocols fail closed.
func modelSupportsClientProtocol(target modelrules.Target, attrs modelcatalog.Attributes) bool {
	source := protocol.ProtocolID(target.ClientProtocol)
	if source == "" {
		return true
	}
	embedding := attrs.Operation == "embedding"
	if embedding || source == protocol.ProtocolEmbeddings {
		return embedding && source == protocol.ProtocolEmbeddings
	}
	switch source {
	case protocol.ProtocolDeepSeekSearch,
		protocol.ProtocolDeepSeekFetch,
		protocol.ProtocolDeepSeekOCR,
		protocol.ProtocolDeepSeekTTS,
		protocol.ProtocolDeepSeekASR,
		protocol.ProtocolCustomVoices:
		// Standalone tool and voice-resource endpoints do not target chat models.
		return false
	case protocol.ProtocolAlphaSearch, protocol.ProtocolWebSearch, protocol.ProtocolXSearch:
		return attrs.Operation == "search"
	case protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits:
		return RequireImageOperation(attrs, source, protocol.ImageIntent{Explicit: true}) == nil
	case protocol.ProtocolVideosGenerations:
		return modelSupportsVideoProtocol(attrs, "generate")
	case protocol.ProtocolVideosEdits:
		return modelSupportsVideoProtocol(attrs, "edit")
	case protocol.ProtocolVideosExtensions:
		return modelSupportsVideoProtocol(attrs, "extend")
	case protocol.ProtocolTTS:
		return attrs.Operation == "speech" || (attrs.Operation == "" && attrs.OutputOnly("audio"))
	case protocol.ProtocolSTT:
		return attrs.Operation == "transcription"
	case protocol.ProtocolVoiceRealtime:
		return attrs.Operation == "realtime"
	case protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolAnthropicMessages, protocol.ProtocolResponsesCompact:
		return modelSupportsTextProtocol(attrs)
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket:
		return modelSupportsTextOrHostedImage(target.Platform, attrs)
	case protocol.ProtocolSystemOne:
		return attrs.Operation == "decision" || (attrs.Operation == "" && modelSupportsTextProtocol(attrs))
	case protocol.ProtocolGeminiGenerateContent:
		switch upstream := protocol.ProtocolID(target.UpstreamProtocol); upstream {
		case "", protocol.ProtocolGeminiGenerateContent:
			return !modelHasSpecializedNonTextOperation(attrs.Operation) && !attrs.OutputOnly("video") && !attrs.OutputOnly("audio")
		case protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits:
			return RequireImageOperation(attrs, upstream, protocol.ImageIntent{Explicit: true}) == nil
		case protocol.ProtocolOpenAIResponses:
			if target.Platform == capability.PlatformOpenAI && target.ProviderType == capability.ProviderTypeOAuth {
				return modelSupportsTextOrHostedImage(target.Platform, attrs)
			}
		}
		return modelSupportsTextProtocol(attrs)
	default:
		return false
	}
}

// modelHasSpecializedNonTextOperation reports whether a catalog operation
// identifies a dedicated non-text workload excluded from conversation routes.
func modelHasSpecializedNonTextOperation(operation string) bool {
	switch operation {
	case "embedding", "reranking", "video", "speech", "transcription", "realtime":
		return true
	default:
		return false
	}
}

// modelSupportsTextProtocol reports whether attrs admits ordinary text routes.
func modelSupportsTextProtocol(attrs modelcatalog.Attributes) bool {
	return !modelHasSpecializedNonTextOperation(attrs.Operation) &&
		!attrs.OutputOnly("image") &&
		!attrs.OutputOnly("video") &&
		!attrs.OutputOnly("audio")
}

// modelSupportsTextOrHostedImage allows text models plus non-Grok image-only
// models served through the hosted Responses image tool.
func modelSupportsTextOrHostedImage(platform string, attrs modelcatalog.Attributes) bool {
	if modelHasSpecializedNonTextOperation(attrs.Operation) || attrs.OutputOnly("video") || attrs.OutputOnly("audio") {
		return false
	}
	return platform != capability.PlatformGrok || !attrs.OutputOnly("image")
}

// modelSupportsVideoProtocol checks explicit video output modality and optional
// declared video operation lists.
func modelSupportsVideoProtocol(attrs modelcatalog.Attributes, operation string) bool {
	if attrs.Operation != "" && attrs.Operation != "video" {
		return false
	}
	support := attrs.OutputSupport("video")
	if support == nil || !*support {
		return false
	}
	if attrs.Media != nil && attrs.Media.VideoOperations != nil {
		return slices.Contains(attrs.Media.VideoOperations, operation)
	}
	return true
}

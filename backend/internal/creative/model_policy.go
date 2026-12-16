package creative

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// model_policy.go resolves creative model candidates through group
// restrictions, provider mappings, and operation capabilities.
// Creative directory names come from finite configuration candidates rather
// than the entire model metadata catalogue. Group mappings and provider rules
// resolve each candidate to a concrete upstream image route, with restrictions
// applied at their configured requested, group-mapped, or upstream stage.
// Wildcard settings cannot themselves become request names, but wildcard rules
// can match the finite candidates.
//
// A query reads each eligible platform provider list once and shares a
// model-attribute session across resolutions. An available route is selected
// in OpenAI, Gemini, then Grok order, combining capabilities across eligible
// providers and separately across each operation. Display resolution can
// continue after attribute errors using name recognition, while submission
// resolution returns those errors before the task is created.

// groupModelPolicy snapshots group admission rules for one query or execution
// attempt, independently of pricing.
type groupModelPolicy struct {
	view *routing.GroupPolicyView // cloned enabled group policy view
}

// creativeModelQuery reuses provider records and model rules for one group.
type creativeModelQuery struct {
	// query shared model attribute session
	attributes *routing.ModelAttributeSession
	// group retains the supplied view while policy clones its routing policy.
	// Callers keep group operation and fallback maps stable throughout this query.
	group  *GroupView       // supplied group view pointer
	policy groupModelPolicy // cloned group model restriction policy
	// queried eligible providers by platform
	providers map[string][]CatalogProvider
}

// newGroupModelPolicy clones an enabled group routing policy for creative
// admission. A disabled policy yields a nil view, whose routing methods
// preserve the requested model and allow unrestricted admission.
func newGroupModelPolicy(policy routing.GroupRoutingPolicy) groupModelPolicy {
	if !policy.Enabled {
		return groupModelPolicy{}
	}
	return groupModelPolicy{view: &routing.GroupPolicyView{
		GroupRoutingPolicy: policy.Clone(),
	}}
}

// ResolveCreativeGroupModelPolicy evaluates requested and group-mapped model
// restrictions against a snapshot of policy and returns the single group-mapped
// model alongside an upstream-stage allowlist predicate.
func ResolveCreativeGroupModelPolicy(policy routing.GroupRoutingPolicy, requested string) (string, bool, func(string) bool) {
	p := newGroupModelPolicy(policy)
	mapped, allowed := p.resolve(requested)
	return mapped, allowed, p.allowsUpstream
}

// resolve returns the single group-mapped model when the configured
// restriction stage permits it. Upstream-stage restrictions are deferred until
// provider model resolution supplies the actual model being sent.
func (p groupModelPolicy) resolve(requested string) (string, bool) {
	mapped := p.view.ResolveModel(requested)
	if p.view.RestrictionSource() != routing.BillingModelSourceUpstream {
		model := routing.ModelForRestriction(p.view.RestrictionSource(), requested, mapped)
		if p.view.IsModelRestricted(model) {
			return "", false
		}
	}
	return mapped, true
}

// allowsUpstream reports whether the final provider model passes an
// upstream-stage group restriction. Other stages were checked during group
// resolution, and a disabled policy permits the model.
func (p groupModelPolicy) allowsUpstream(model string) bool {
	return p.view.RestrictionSource() != routing.BillingModelSourceUpstream || !p.view.IsModelRestricted(model)
}

// candidates returns sorted concrete names collected from supplied
// configuration, group policy, and schedulable providers. Blank names and
// names containing wildcard characters are omitted.
//
// Both source and target names in group mappings contribute finite candidates,
// while providers contribute configured request names and mapping sources.
// Candidate inclusion alone grants no route permission: resolve later checks
// group restrictions, provider support, protocols, and image capability before
// a name reaches the catalogue.
func (p groupModelPolicy) candidates(configured []string, providers []CatalogProvider) []string {
	models := make(map[string]struct{})
	add := func(values ...string) {
		for _, model := range values {
			model = strings.TrimSpace(model)
			// Rules may contain wildcard patterns, but the
			// directory submits concrete names.
			// Keep patterns out of this finite candidate set so
			// route matching, rather
			// than a pattern string itself, determines each public entry.
			if model != "" && !strings.ContainsAny(model, "*?") {
				models[model] = struct{}{}
			}
		}
	}
	add(configured...)
	if p.view != nil {
		add(p.view.AllowedModels...)
		for source, target := range p.view.ModelMapping {
			add(source, target)
		}
	}
	for _, provider := range providers {
		if provider == nil || !provider.IsSchedulable() {
			continue
		}
		add(provider.GetConfiguredRequestModels()...)
		for model := range provider.GetModelMapping() {
			add(model)
		}
	}
	result := make([]string, 0, len(models))
	for model := range models {
		result = append(result, model)
	}
	sort.Strings(result)
	return result
}

// prepareCreativeModels reads eligible providers once for each platform with
// group operations. Missing provider readers, nil groups, or ClaudeCodeOnly
// groups return a nil query; provider read errors abort preparation.
func (s *Public) prepareCreativeModels(ctx context.Context, group *GroupView) (*creativeModelQuery, error) {
	if s.ProviderRepo == nil || group == nil || group.ClaudeCodeOnly {
		return nil, nil
	}
	query := &creativeModelQuery{group: group, policy: newGroupModelPolicy(group.RoutingPolicy), providers: map[string][]CatalogProvider{}}
	query.attributes = s.Attributes.NewSession()
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformGrok} {
		if len(group.Operations[platform]) == 0 {
			continue
		}
		providers, err := s.ProviderRepo.ListSchedulableByGroupIDAndPlatform(ctx, group.ID, platform)
		if err != nil {
			return nil, err
		}
		query.providers[platform] = providers
	}
	return query, nil
}

// creativeSettingsModels returns model names configured for the exact supplied
// group identifier.
func creativeSettingsModels(settings []CreativeModelSetting, groupID int64) []string {
	var models []string
	for _, setting := range settings {
		if setting.GroupID == groupID {
			models = append(models, setting.Model)
		}
	}
	return models
}

// candidates combines configured names with the supplied group custom model
// list. A nil query returns nil, and the cloned policy filters and sorts
// candidates across the prepared platform providers.
func (q *creativeModelQuery) candidates(configured []string) []string {
	if q == nil {
		return nil
	}
	var providers []CatalogProvider
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformGrok} {
		providers = append(providers, q.providers[platform]...)
	}
	models := append([]string(nil), configured...)
	models = append(models, q.group.ModelsList...)
	return q.policy.candidates(models, providers)
}

// resolveModels returns routes for distinct input names that resolve
// successfully. Cancellation returns the context error before each name,
// unavailable routes are omitted, and display attribute errors follow resolve
// display handling.
func (q *creativeModelQuery) resolveModels(ctx context.Context, models []string) (map[string]creativeModelRoute, error) {
	out := make(map[string]creativeModelRoute)
	for _, model := range models {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, exists := out[model]; exists {
			continue
		}
		if route, ok, err := q.resolve(ctx, model, true); err != nil {
			return nil, err
		} else if ok {
			out[model] = route
		}
	}
	return out, nil
}

// resolve combines eligible image routes across active group platforms for a
// concrete request name. Nil queries, cancelled contexts, blank names, and
// wildcard names report unavailable with no error.
//
// Group mapping precedes provider mapping and staged restrictions. Each
// provider operation must pass its protocol route, model input modalities, and
// declared image_operations before attribute resolution, and final output
// modalities must explicitly include image. Single-platform groups retain their
// platform identifier, while mixed-platform groups leave Platform empty so
// execution can fail over across all group-allowed platforms and filter
// operation-specific adapters (such as inpaint or GIF) per attempt.
func (q *creativeModelQuery) resolve(ctx context.Context, model string, display bool) (creativeModelRoute, bool, error) {
	if q == nil || ctx.Err() != nil || strings.TrimSpace(model) == "" || strings.ContainsAny(model, "*?") {
		return creativeModelRoute{}, false, nil
	}
	mapped, allowed := q.policy.resolve(model)
	if !allowed {
		return creativeModelRoute{}, false, nil
	}
	var capabilityErr error
	route := creativeModelRoute{OperationAttributes: map[string]modelcatalog.Attributes{}}
	var matchedPlatforms []string
	var values []modelcatalog.Attributes
	perOperation := map[string][]modelcatalog.Attributes{}

	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformGrok} {
		platformMatched := false
		for _, provider := range q.providers[platform] {
			if provider == nil || provider.PlatformID() != platform || !provider.IsSchedulable() || !provider.IsModelSupported(mapped) {
				continue
			}
			finalModel := mappedCatalogModel(provider, mapped)
			if !q.policy.allowsUpstream(finalModel) {
				continue
			}
			for _, operation := range q.group.Operations[platform] {
				var source, upstream protocol.ProtocolID
				for _, candidate := range OperationRoutes([]string{platform}, operation, q.group.AllowsProtocol) {
					if selected, ok := provider.ResolveProtocol(candidate.Source, q.group.ProtocolFallbacks, ImageOperationIntent(operation)); ok {
						source, upstream = candidate.Source, selected
						break
					}
				}
				if upstream == "" {
					continue
				}
				target := modelrules.Target{Platform: platform, Model: finalModel}
				if aware, ok := provider.(interface {
					// AttributeTarget supplies
					// provider-specific identity for
					// selected model attributes.
					AttributeTarget(string) modelrules.Target
				}); ok {
					target = aware.AttributeTarget(finalModel)
				}
				target.ClientProtocol = string(source)
				target.UpstreamProtocol = string(upstream)
				resolved, err := q.attributes.Resolve(ctx, q.group.ID, target)
				if err != nil {
					return creativeModelRoute{}, false, err
				}
				if err := routing.RequireImageOutput(resolved.Attributes); err != nil {
					capabilityErr = err
					continue
				}
				if !creativeAttributesAllowOperation(resolved.Attributes, operation) {
					continue
				}
				if resolved.Attributes.Media != nil {
					formats := normalizeRouteOutputFormats(
						resolved.Attributes.Media.OutputFormats,
						operation != CreativeOperationInpaint && source != protocol.ProtocolGeminiGenerateContent && provider.SupportsImageGIF(source),
					)
					resolved.Attributes = modelcatalog.Merge(resolved.Attributes, modelcatalog.Attributes{
						Media: &modelcatalog.MediaCapabilities{OutputFormats: formats},
					})
				}
				platformMatched = true
				if route.Model == "" {
					route.Model = finalModel
				}
				if route.ReferenceModel == "" {
					if resolved.ReferenceModel != "" {
						route.ReferenceModel = resolved.ReferenceModel
					} else if resolved.Target.AttributeModel != "" {
						route.ReferenceModel = resolved.Target.AttributeModel
					}
				}
				if !slices.Contains(route.Operations, operation) {
					route.Operations = append(route.Operations, operation)
				}
				perOperation[operation] = append(perOperation[operation], resolved.Attributes)
				values = append(values, resolved.Attributes)
			}
		}
		if platformMatched {
			matchedPlatforms = append(matchedPlatforms, platform)
		}
	}

	if len(route.Operations) > 0 {
		if len(matchedPlatforms) == 1 {
			route.Platform = matchedPlatforms[0]
		}
		orderedOps := make([]string, 0, len(route.Operations))
		for _, candidateOp := range CreativeOperationOrder {
			if slices.Contains(route.Operations, candidateOp) {
				orderedOps = append(orderedOps, candidateOp)
			}
		}
		route.Operations = orderedOps
		route.Attributes = creativeCommonAttributes(values)
		for operation, attributes := range perOperation {
			route.OperationAttributes[operation] = creativeCommonAttributes(attributes)
		}
		return route, true, nil
	}
	if !display && capabilityErr != nil {
		return creativeModelRoute{}, false, capabilityErr
	}
	return creativeModelRoute{}, false, nil
}

// creativeAttributesAllowOperation checks whether resolved model input
// modalities and declared media.image_operations permit operation.
func creativeAttributesAllowOperation(attrs modelcatalog.Attributes, operation string) bool {
	if operation == CreativeOperationEdit || operation == CreativeOperationInpaint {
		if attrs.InputModalities != nil && len(*attrs.InputModalities) > 0 && !slices.Contains(*attrs.InputModalities, "image") {
			return false
		}
	}
	if attrs.Media != nil && len(attrs.Media.ImageOperations) > 0 {
		if !CreativeContainsOption(attrs.Media.ImageOperations, operation) {
			return false
		}
	}
	return true
}

// normalizeRouteOutputFormats preserves catalog static output formats (such as
// png, jpeg, webp) while retaining gif only when allowGIF is true.
func normalizeRouteOutputFormats(raw []string, allowGIF bool) []string {
	out := make([]string, 0, max(1, len(raw)))
	for _, format := range raw {
		normalized := strings.ToLower(strings.TrimSpace(format))
		if normalized == "jpg" {
			normalized = "jpeg"
		}
		switch normalized {
		case "png", "jpeg", "webp":
			if !slices.Contains(out, normalized) {
				out = append(out, normalized)
			}
		case "gif":
			if allowGIF && !slices.Contains(out, "gif") {
				out = append(out, "gif")
			}
		}
	}
	if len(out) == 0 {
		return []string{"png"}
	}
	return out
}

// creativeCommonAttributes keeps common controls across candidate providers and
// unions selectable output formats (including GIF when any route for the
// operation supports animation).
func creativeCommonAttributes(values []modelcatalog.Attributes) modelcatalog.Attributes {
	attrs, _ := modelcatalog.Common(values)
	var unionFormats []string
	for _, value := range values {
		if value.Media == nil {
			continue
		}
		for _, format := range value.Media.OutputFormats {
			normalized := strings.ToLower(strings.TrimSpace(format))
			if normalized != "" && !slices.Contains(unionFormats, normalized) {
				unionFormats = append(unionFormats, normalized)
			}
		}
	}
	if len(unionFormats) > 0 {
		if attrs.Media == nil {
			attrs.Media = &modelcatalog.MediaCapabilities{}
		}
		attrs.Media.OutputFormats = unionFormats
	}
	return attrs
}

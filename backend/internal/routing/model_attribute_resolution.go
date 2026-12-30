package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// model_attribute_resolution.go resolves route attributes against catalogue
// and group-profile snapshots retained for a request.
// A request can retry providers or switch protocols while model metadata is
// published independently. Its attribute session pins one catalogue View, reads
// each group's profile once, and resolves later attempts against that retained
// input.
//
// A single mutex protects first profile reads and route-cache publication,
// including the repository call and JSON copying. Read or copy failures remain
// cached so later attempts cannot switch to a different configuration
// mid-request. Read-only summaries borrow immutable values. Request encoders
// get detached copies bound to the current provider. A new session observes
// the next catalogue and profile revision.

// modelAttributeContextKey identifies the request-local attribute session in
// context values.
type modelAttributeContextKey struct{}

// ModelAttributeMatch narrows an override to routes matching every populated
// field.
type ModelAttributeMatch struct {
	// optional provider platform selector
	Platform string `json:"platform,omitempty"`
	// optional provider authentication selector
	ProviderType string `json:"provider_type,omitempty"`
	// optional payg or coding selector
	ProviderMode string `json:"provider_mode,omitempty"`
	Site         string `json:"site,omitempty"` // optional regional site selector
	// optional client entry selector
	ClientProtocol string `json:"client_protocol,omitempty"`
	// optional upstream protocol selector
	UpstreamProtocol string `json:"upstream_protocol,omitempty"`
}

// attributeGroupResult retains one group's loaded configuration, failure, and
// resolved route cache.
type attributeGroupResult struct {
	// config and err retain the first profile load and JSON copy result.
	// resolutions uses that retained profile until a new session is created,
	// including after a failure.
	config *ModelAttributeConfig // retained copied group profile
	err    error                 // retained profile loading failure
	// detached resolutions by route value
	resolutions map[modelrules.TargetKey]modelrules.Resolution
}

// ModelAttributeSession pins a catalogue view and serializes group profile
// loading across request attempts.
type ModelAttributeSession struct {
	service *ModelAttributeService // service creating this session
	view    modelrules.View        // pinned catalogue publication view
	// mu protects groups, including repository reads and profile copying on the
	// first access. Resolve serializes route computation under this same lock
	// before publishing cache entries.
	mu     sync.Mutex                     // profile and route-cache mutex
	groups map[int64]attributeGroupResult // profile results by group identifier
}

// Matches reports whether every populated selector equals its target field
// exactly. A nil receiver or empty selector matches all routes; callers supply
// selector spellings consistent with the resolved target values.
func (m *ModelAttributeMatch) Matches(target modelrules.Target) bool {
	if m == nil {
		return true
	}
	for _, pair := range [][2]string{{m.Platform, target.Platform}, {m.ProviderType, target.ProviderType}, {m.ProviderMode, target.ProviderMode}, {m.Site, target.Site}, {m.ClientProtocol, target.ClientProtocol}, {m.UpstreamProtocol, target.UpstreamProtocol}} {
		if pair[0] != "" && pair[0] != pair[1] {
			return false
		}
	}
	return true
}

// specificity counts the constraints applied to an already matching route.
func (m *ModelAttributeMatch) specificity() int {
	if m == nil {
		return 0
	}
	count := 0
	for _, value := range [...]string{m.Platform, m.ProviderType, m.ProviderMode, m.Site, m.ClientProtocol, m.UpstreamProtocol} {
		if value != "" {
			count++
		}
	}
	return count
}

// Validate checks populated route selectors against declared platform,
// provider, mode, site, and protocol values. Nil receivers are valid, and each
// field is checked independently rather than validating complete provider
// combinations.
func (m *ModelAttributeMatch) Validate() error {
	if m == nil {
		return nil
	}
	if m.Platform != "" && !slices.Contains([]string{"openai", "anthropic", "gemini", "antigravity", "grok", "qoder", "kimi", "zhipu", "deepseek", "minimax", "jev"}, m.Platform) {
		return fmt.Errorf("unknown platform %q", m.Platform)
	}
	if m.ProviderType != "" && !slices.Contains([]string{"apikey", "oauth", "setup-token", "bedrock", "service_account", "cosy", "upstream"}, m.ProviderType) {
		return fmt.Errorf("unknown provider type %q", m.ProviderType)
	}
	if m.ProviderMode != "" && m.ProviderMode != "payg" && m.ProviderMode != "coding" {
		return fmt.Errorf("provider mode must be payg or coding")
	}
	if m.Site != "" && m.Site != "cn" && m.Site != "global" {
		return fmt.Errorf("site must be cn or global")
	}
	for _, value := range []string{m.ClientProtocol, m.UpstreamProtocol} {
		if value == "" {
			continue
		}
		found := false
		for _, item := range capability.ProtocolCatalog() {
			if string(item.ID) == value {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown protocol %q", value)
		}
	}
	return nil
}

// view returns the service's current catalogue View when its provider is
// configured. A single-model reader can supply the base layer instead. Nil
// services retain a zero view for local platform resolution.
func (s *ModelAttributeService) view() modelrules.View {
	if s != nil && s.Catalog.View != nil {
		return s.Catalog.View()
	}
	if s != nil {
		return modelrules.ViewFromLookup(s.Catalog.Lookup)
	}
	return modelrules.View{}
}

// sessionFor reuses only this service's request snapshot. Standalone
// administrative reads acquire a fresh snapshot for each invocation.
func (s *ModelAttributeService) sessionFor(ctx context.Context) *ModelAttributeSession {
	if session := ModelAttributesFromContext(ctx); session != nil && session.service == s {
		return session
	}
	return s.NewSession()
}

// NewSession pins the current catalogue View and allocates empty per-group
// resolution storage. It performs no profile reads; the first Resolve call
// loads the requested group under the session mutex.
func (s *ModelAttributeService) NewSession() *ModelAttributeSession {
	return &ModelAttributeSession{service: s, view: s.view(), groups: map[int64]attributeGroupResult{}}
}

// WithContext attaches this session to a new phase of the same request.
// The destination context keeps its cancellation and deadline. Selection and
// background execution share the pinned catalogue, group profile, and cached
// failures through this session; independent requests create a new session.
func (s *ModelAttributeSession) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, modelAttributeContextKey{}, s)
}

// WithModelAttributes attaches a new attribute session to the supplied context
// and pins its catalogue. Callers create separate sessions for independent
// background work and each WebSocket turn that should observe updates.
func WithModelAttributes(ctx context.Context, service *ModelAttributeService) context.Context {
	return service.NewSession().WithContext(ctx)
}

// ModelAttributesFromContext returns the attribute session stored under the
// private context key. Missing or differently typed values return nil, allowing
// callers to use service-level resolution instead.
func ModelAttributesFromContext(ctx context.Context) *ModelAttributeSession {
	value, _ := ctx.Value(modelAttributeContextKey{}).(*ModelAttributeSession)
	return value
}

// RenewModelAttributes replaces an existing context session with a fresh
// session from its service. Contexts without a session are returned unchanged;
// renewed sessions observe later catalogue and profile reads.
func RenewModelAttributes(ctx context.Context) context.Context {
	if session := ModelAttributesFromContext(ctx); session != nil {
		return WithModelAttributes(ctx, session.service)
	}
	return ctx
}

// CopyModelAttributes attaches source's existing attribute session to target
// when present. The contexts then share the same pinned catalogue, profile
// failures, and route cache; absent sessions leave target unchanged.
func CopyModelAttributes(target, source context.Context) context.Context {
	if session := ModelAttributesFromContext(source); session != nil {
		return context.WithValue(target, modelAttributeContextKey{}, session)
	}
	return target
}

// PrimeGroups batch-loads unprimed positive group profiles into the session so
// multi-group catalogue queries avoid one repository round-trip per group.
// Batch-read failures leave unprimed entries absent so subsequent Resolve calls
// fall back to per-group loading and isolate a single corrupt profile.
func (s *ModelAttributeSession) PrimeGroups(ctx context.Context, groupIDs []int64) {
	// Optional prefetch: missing entries are retried independently on demand.
	_ = s.loadGroups(ctx, groupIDs)
}

// loadGroups returns batch failures to callers that require a complete batch.
func (s *ModelAttributeSession) loadGroups(ctx context.Context, groupIDs []int64) error {
	if s == nil || s.service == nil || s.service.Repo == nil || len(groupIDs) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	missing := make([]int64, 0, len(groupIDs))
	seen := make(map[int64]struct{}, len(groupIDs))
	for _, id := range groupIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, found := s.groups[id]; !found {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	configs, err := s.service.Repo.ForGroups(ctx, missing)
	if err != nil {
		return err
	}
	for _, id := range missing {
		s.groups[id] = newAttributeGroup(configs[id], nil)
	}
	return nil
}

// newAttributeGroup detaches profiles from the repository before a request
// starts sharing them across qualification, display and forwarding.
func newAttributeGroup(config *ModelAttributeConfig, err error) attributeGroupResult {
	group := attributeGroupResult{err: err, resolutions: make(map[modelrules.TargetKey]modelrules.Resolution)}
	if err != nil || config == nil {
		return group
	}
	body, err := json.Marshal(config)
	if err != nil {
		group.err = err
		return group
	}
	group.config = &ModelAttributeConfig{}
	group.err = json.Unmarshal(body, group.config)
	return group
}

// Resolve gives execution callers an isolated copy bound to the actual route.
// Attributes may be shared across equivalent services, but pricing headers,
// provider views and the raw address always come from this attempt.
func (s *ModelAttributeSession) Resolve(ctx context.Context, groupID int64, target modelrules.Target) (modelrules.Resolution, error) {
	result, err := s.readRoute(ctx, groupID, target, target.Key())
	if err != nil {
		return modelrules.Resolution{}, err
	}
	current := target.WithServiceIdentity()
	current.AttributeModel = result.Target.AttributeModel
	result.Target = current
	return result.Clone(), nil
}

// readRoute returns immutable capability evidence. Callers must use their
// own target for route identity. The full key also serves display deduplication
// and tier pricing, so those callers can compute it once.
func (s *ModelAttributeSession) readRoute(ctx context.Context, groupID int64, target modelrules.Target, key modelrules.TargetKey) (modelrules.Resolution, error) {
	if s == nil || s.service == nil {
		return (modelrules.View{}).Resolve(target, modelcatalog.Attributes{}), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	group := s.groupLocked(ctx, groupID)
	if group.err != nil {
		return modelrules.Resolution{}, apperror.ServiceUnavailable("MODEL_ATTRIBUTES_UNAVAILABLE", "model attribute configuration is unavailable")
	}
	identity := key.ForAttributes()
	if result, ok := group.resolutions[identity]; ok {
		return result, nil
	}
	// The input cap belongs to the caller. Detach it before retaining the route.
	if target.OllamaOutputCap != nil {
		target.OllamaOutputCap = new(*target.OllamaOutputCap)
	}
	result := s.service.resolve(s.view, group.config, target, s.service.identityCandidates())
	group.resolutions[identity] = result
	return result, nil
}

// groupLocked pins the first profile or error for a group. Callers hold mu.
func (s *ModelAttributeSession) groupLocked(ctx context.Context, groupID int64) attributeGroupResult {
	if group, found := s.groups[groupID]; found {
		return group
	}
	var config *ModelAttributeConfig
	var err error
	if groupID > 0 && s.service.Repo != nil {
		config, err = s.service.Repo.ForGroup(ctx, groupID)
	}
	group := newAttributeGroup(config, err)
	s.groups[groupID] = group
	return group
}

// resolve detects the target's service identity and merges its matching active
// profile into the supplied catalogue View. A reference resolves the target
// against the same route and restores the actual outbound identity afterward.
// Inactive or absent profiles supply no override.
//
// Full publications and single-model readers supply the same base layer.
// Provider observations and group rules are applied by the retained View.
// The resolution retains the outbound route identity while rule matching can
// expand equivalent resource spellings; callers choose whether returned values
// need additional cloning.
func (s *ModelAttributeService) resolve(view modelrules.View, config *ModelAttributeConfig, target modelrules.Target, candidates func(string) []string) modelrules.Resolution {
	target = target.WithServiceIdentity()
	original := target
	reference := ""
	override := modelcatalog.Attributes{}
	if config != nil && config.Status == StatusActive {
		rule := config.matchRule(target.Model, candidates, target)
		if rule != nil && rule.ReferenceModel != "" {
			reference = rule.ReferenceModel
			target = target.ForReference(reference)
			rule = config.matchRule(target.Model, candidates, target)
			if rule == nil && target.Model != reference {
				rule = config.matchRule(reference, candidates, target)
			}
			if rule != nil && rule.ReferenceModel != "" {
				// Invalid persisted chains remain unknown; using either source or target
				// defaults would hide a configuration that the save API rejects.
				return modelrules.Resolution{Target: original, ReferenceModel: reference, Version: view.Version(), Sources: map[string]string{}}
			}
		}
		if rule != nil {
			override = rule.Attributes
		}
	}
	if reference != "" {
		return view.ResolveReference(original, reference, override)
	}
	return view.Resolve(target, override)
}

// Preview applies a draft or stored profile to already enumerated configured
// routes. Route enumeration precedes capability filtering so a draft can add
// a missing capability and show the same values used by subsequent requests.
func (s *ModelAttributeService) Preview(ctx context.Context, groupID int64, targets []modelrules.Target, draft *ModelAttributeConfig) ([]modelrules.Resolution, error) {
	config := draft
	if draft != nil {
		if err := draft.validateRules(); err != nil {
			return nil, err
		}
	}
	if config == nil && s.Repo != nil {
		var err error
		config, err = s.Repo.ForGroup(ctx, groupID)
		if err != nil {
			return nil, err
		}
	}
	result := make([]modelrules.Resolution, 0, len(targets))
	view := s.sessionFor(ctx).view
	candidates := s.identityCandidates()
	for _, target := range targets {
		result = append(result, s.resolve(view, config, target, candidates))
	}
	return result, nil
}

// IsModelAttributeError identifies local capability or attribute configuration failures.
// Callers present these errors through their client protocol and exclude them
// from upstream health feedback because no failed upstream exchange is established.
func IsModelAttributeError(err error) bool {
	switch apperror.Reason(err) {
	case "MODEL_CAPABILITY_UNKNOWN", "MODEL_CAPABILITY_UNSUPPORTED", "MODEL_ATTRIBUTES_UNAVAILABLE":
		return true
	default:
		return false
	}
}

// RequireImageOutput validates declared image output before an image operation.
// Missing declarations and explicit rejection use separate local errors, so
// callers can distinguish incomplete configuration from a known unsupported route.
func RequireImageOutput(attributes modelcatalog.Attributes) error {
	supported := attributes.OutputSupport("image")
	if supported == nil {
		return apperror.BadRequest("MODEL_CAPABILITY_UNKNOWN", "image output capability is unknown; configure model attributes before requesting images")
	}
	if !*supported {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model route does not support image output")
	}
	return nil
}

// Unavailable reports whether the session retains any group profile loading or
// copying error. A nil session returns false, and the mutex provides a
// consistent inspection while route resolution continues.
func (s *ModelAttributeSession) Unavailable() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, group := range s.groups {
		if group.err != nil {
			return true
		}
	}
	return false
}

// identityCandidates obtains the configured model-identity expansion function
// for override matching. An absent provider returns nil, leaving matches based
// on the supplied full model identity alone.
func (s *ModelAttributeService) identityCandidates() func(string) []string {
	if s.Catalog.Candidates != nil {
		return s.Catalog.Candidates()
	}
	return nil
}

// RequireImageOperation checks one resolved model for both discovery and
// execution. An edit always needs at least one reference and every operation
// needs an output, even when a catalogue query has no concrete request yet.
// @project-doc docs/interfaces/protocol_capabilities.md#group_protocol_routes
func RequireImageOperation(attributes modelcatalog.Attributes, source protocol.ProtocolID, intent protocol.ImageIntent) error {
	if err := RequireImageOutput(attributes); err != nil {
		return err
	}
	operation := "generate"
	if intent.Mask {
		operation = "inpaint"
	} else if intent.Edit || source == protocol.ProtocolImagesEdits {
		operation = "edit"
	}
	if operation != "generate" {
		if inputs := attributes.InputModalities; inputs != nil && !slices.Contains(*inputs, "image") {
			return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model does not accept image input")
		}
		intent.References = max(1, intent.References)
	}
	media := attributes.Media
	if media == nil {
		return nil
	}
	if media.ImageOperations != nil && !slices.Contains(media.ImageOperations, operation) {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model does not support the requested image operation")
	}
	if media.MaxReferenceImages != nil && intent.References > *media.MaxReferenceImages {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model does not support this many reference images")
	}
	if media.MaxOutputCount != nil && max(1, intent.Count) > *media.MaxOutputCount {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model does not support this many output images")
	}
	return nil
}

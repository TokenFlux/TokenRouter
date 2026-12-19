package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// models.go builds model lists from requestable group models, custom
// visibility rules, and API-key aliases.
// Model list entries describe names that pass configured group and provider
// rules; they do not prove that an upstream account will accept a later
// request. Custom lists intersect that eligible set, then Key mappings
// contribute concrete aliases whose targets are still available. For ordinary
// Keys, a forced platform selects the response family and constrains resolution.
//
// Composite Keys aggregate authorized groups in binding order and attach each
// configured prefix to model names after alias expansion. Subscription-only
// Keys also require the selected subscription to cover each group. This
// ordering keeps a displayed alias tied to one permitted target and group,
// while deduplication retains the first occurrence. Metadata lookup supplies
// display fields after eligibility has been established.

// ModelsBackend supplies request identity and model eligibility for HTTP
// catalogue responses.
type ModelsBackend interface {
	// Access returns the current request Key and its presence flag.
	// Implementations can supply request-local storage; handlers inspect the
	// returned pointer before using group, alias or funding information.
	Access(*gin.Context) (*apikey.APIKey, bool)
	// ForcedPlatform returns the optional platform restriction supplied by route
	// middleware. A false presence flag or blank name allows ordinary list
	// resolution across platforms; a supplied platform constrains its candidate
	// scope.
	ForcedPlatform(*gin.Context) (string, bool)
	// Available reports whether configured model eligibility resolution is
	// currently bound.
	Available() bool
	// Resolve validates finite configured candidates for the supplied group and
	// optional platform. A nil group permits the implementation's unbound
	// catalogue scope; failure can produce an empty restricted result.
	Resolve(context.Context, *int64, string) routing.RequestableModelsResult
	// ResolveSelected validates only the supplied concrete names under one group
	// and platform. Single-resource callers pass a requested name and possible
	// exact alias target, keeping their lookup separate from complete list
	// enumeration.
	ResolveSelected(context.Context, *int64, string, []string) routing.RequestableModelsResult
	// PreferredSubscription returns the selected subscription eligible for
	// catalogue filtering. Subscription-only composite display requires a nonnil
	// result with a true presence flag before considering any bound group.
	PreferredSubscription(*gin.Context) (*billing.UserSubscription, bool)
	// SelectGemini obtains a model resource reader for the supplied group.
	SelectGemini(context.Context, *int64) (GeminiModelReader, error)
	// HasAntigravity reports whether the supplied group has Antigravity provider
	// candidates.
	HasAntigravity(context.Context, *int64) (bool, error)
	// CapacityLimited marks request telemetry for unavailable scheduler
	// candidates. Other errors leave that capacity classification unchanged,
	// allowing callers to separate a local model-policy failure from the absence
	// of usable providers.
	CapacityLimited(*gin.Context, error)
	// SafeModelSegment reports whether a model name is permitted as one URL
	// segment.
	SafeModelSegment(string) bool
}

// GeminiModelReader reads buffered model resources through a selected
// execution target.
type GeminiModelReader interface {
	// Read performs a buffered model query at the supplied path under ctx. The
	// response can accompany an error, so callers handle both observations
	// according to their HTTP presentation policy.
	Read(context.Context, string) (*ModelHTTPResponse, error)
}

// ModelHTTPResponse holds buffered status, headers and bytes from a model
// query.
type ModelHTTPResponse struct {
	StatusCode int         // upstream HTTP response status
	Headers    http.Header // buffered upstream response headers
	Body       []byte      // buffered upstream response bytes
}
type (
	// ModelsCatalog names the metadata lookup interface used by HTTP model
	// writers.
	ModelsCatalog = modeldisplay.Catalog
	// ModelsHandler combines configured model eligibility with protocol-specific
	// list and resource presentation.
	ModelsHandler struct {
		RequestLifetime // application active-request barrier binding

		backend ModelsBackend // identity and eligibility operations
		catalog ModelsCatalog // protocol display metadata lookup
		// attributes resolves group display overrides when supplied. A nil service
		// leaves standard lists to use the optional catalogue attributes capability.
		attributes *routing.ModelAttributeService
	}
)

type (
	// ClaudeModel names the Claude-compatible metadata value written by model
	// responses.
	ClaudeModel = modeldisplay.ClaudeModel
	// OpenAIModel names the OpenAI metadata value supplied by catalogue lookup.
	OpenAIModel = modeldisplay.OpenAIModel
	// GrokModel names the xAI metadata value extended with reasoning choices.
	GrokModel = modeldisplay.GrokModel
	// GeminiModel names the Gemini model resource value returned by HTTP
	// queries.
	GeminiModel = modeldisplay.GeminiModel
	// GeminiModelsList names the Gemini list envelope containing visible model
	// resources.
	GeminiModelsList = modeldisplay.GeminiModelsList
)

// grokReasoningEffortOption represents one client-selectable effort and its
// displayed default flag.
type grokReasoningEffortOption struct {
	Value   string `json:"value"`             // upstream effort selection value
	Label   string `json:"label"`             // client effort display label
	Default bool   `json:"default,omitempty"` // displayed default option flag
}

// grokModelListItem combines xAI model metadata with optional effort
// selection fields.
type grokModelListItem struct {
	GrokModel // base xAI model metadata
	// SupportsReasoningEffort, ReasoningEffort and ReasoningEfforts are populated
	// together when display attributes expose effort values. The selected default
	// is high when present, otherwise the first supplied option.
	// effort selection available flag
	SupportsReasoningEffort bool `json:"supportsReasoningEffort,omitempty"`
	// selected default effort value
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// ordered selectable effort options
	ReasoningEfforts []grokReasoningEffortOption `json:"reasoningEfforts,omitempty"`
	Type             string                      `json:"type"` // client model object type
	// empty catalogue creation timestamp
	CreatedAt string `json:"created_at"`
}

// NewModelsHandler binds eligibility and metadata providers for HTTP
// catalogue requests. The first optional attribute service supplies group
// display overrides; additional values are ignored and missing or nil values
// leave that service disabled.
func NewModelsHandler(backend ModelsBackend, catalog ModelsCatalog, attributes ...*routing.ModelAttributeService) *ModelsHandler {
	result := &ModelsHandler{backend: backend, catalog: catalog}
	if len(attributes) > 0 {
		result.attributes = attributes[0]
	}
	return result
}

// Models resolves the local catalogue once for both standard discovery
// and optional Codex metadata. Forced-platform endpoints retain their
// existing presentation.
func (h *ModelsHandler) Models(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()
	c.Header("Cache-Control", "private, no-store")
	key, _ := h.backend.Access(c)
	var platform string
	if forced, ok := h.backend.ForcedPlatform(c); ok {
		platform = strings.TrimSpace(forced)
	}
	mode := standardCatalog
	if platform == "" {
		mode = codexCatalogMode(c)
	}
	list, err := h.resolveModelList(c, key, modelQuery{platform: platform, mode: mode})
	if err != nil {
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, http.StatusServiceUnavailable, "api_error", "MODEL_ATTRIBUTES_UNAVAILABLE", err.Error(), false, false)
		return
	}
	if mode == explicitCodexCatalog {
		if !list.enabled {
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, http.StatusForbidden, "permission_error", "CODEX_MODEL_CATALOG_DISABLED", "Codex model catalog is disabled for this API key's groups", false, false)
			return
		}
		c.JSON(http.StatusOK, gin.H{"models": list.codex})
		return
	}
	if key != nil && key.IsComposite {
		list.write(c, compositeModelItems(list.items))
	} else if platform == "" || (platform == capability.PlatformOpenAI && key != nil && key.Group.CustomModelsListEnabled()) {
		list.write(c, h.unifiedModelItems(list.items))
	} else {
		h.writePlatformModels(c, platform, list.items)
	}
}

// AntigravityModels lists names eligible for the forced Antigravity route in
// a Claude-compatible envelope. Composite Keys use the same platform
// restriction while aggregating their permitted bindings. Ordinary Keys apply
// custom-list filtering and concrete aliases to resolved names.
//
// A bound group, a restricted result, or available model IDs determines the
// resolved presentation path. Missing catalogue support and an empty unbound
// result still produce an empty list. No synthetic platform model is
// introduced to fill a failed or absent resolution.
func (h *ModelsHandler) AntigravityModels(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	apiKey, _ := h.backend.Access(c)
	c.Header("Cache-Control", "private, no-store")
	list, err := h.resolveModelList(c, apiKey, modelQuery{platform: capability.PlatformAntigravity})
	if err != nil {
		if apiKey != nil && apiKey.IsComposite {
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, http.StatusServiceUnavailable, "api_error", "MODEL_ATTRIBUTES_UNAVAILABLE", err.Error(), false, false)
		} else {
			DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, http.StatusServiceUnavailable, "api_error", err.Error(), false)
		}
		return
	}
	if apiKey != nil && apiKey.IsComposite {
		list.write(c, compositeModelItems(list.items))
		return
	}
	h.writePlatformModels(c, capability.PlatformAntigravity, list.items)
}

// CompositePreferredSubscription supplies subscription-only catalogue
// filtering and a readiness flag. Other billing modes return nil and true;
// subscription mode requires a present nonnil backend subscription before
// bindings can be displayed.
func (h *ModelsHandler) CompositePreferredSubscription(c *gin.Context, apiKey *apikey.APIKey) (*billing.UserSubscription, bool) {
	if apikey.APIKeyEffectiveBillingMode(apiKey) != billing.APIKeyBillingModeSubscription {
		return nil, true
	}
	subscription, ok := h.backend.PreferredSubscription(c)
	if !ok || subscription == nil {
		return nil, false
	}
	return subscription, true
}

// CompositeGroupAvailableToUser checks active-group, user-binding and
// selected-subscription eligibility for catalogue display. Missing Key, user
// or group rejects the binding; subscription-only Keys also require the
// preferred subscription to permit that group.
func CompositeGroupAvailableToUser(apiKey *apikey.APIKey, preferredSubscription *billing.UserSubscription, group *routing.Group) bool {
	if apiKey == nil || apiKey.User == nil || group == nil || !group.IsActive() {
		return false
	}
	if apikey.APIKeyEffectiveBillingMode(apiKey) == billing.APIKeyBillingModeSubscription && !billing.SubscriptionAllowsGroup(preferredSubscription, group.ID) {
		return false
	}
	return apiKey.User.CanBindGroup(group.ID, group.IsExclusive)
}

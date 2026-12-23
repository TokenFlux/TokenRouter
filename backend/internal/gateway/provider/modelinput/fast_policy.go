package modelinput

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// fast_policy.go applies group and API Key Fast Mode and 1M Context policies to
// Anthropic speed and beta signaling across official and compatible channels.
// Forced Fast mode depends on group Anthropic policy, trusted Key policy, and
// the selected group's effective price capability. The shared lookup also
// supplies OpenAI tier eligibility. Anthropic rewriting treats body speed and
// beta headers as one requested mode: group block rejects disallowed requests,
// group filter or key force-off strips disallowed signaling across every
// Anthropic Messages channel, and eligible direct API Key traffic can gain
// speed and its beta token together.
//
// The admitted RoutePlan supplies pricing model identity according to its
// billing-model source before a fallback model is considered, keeping
// capability checks decoupled from observability telemetry and tied to the
// group's price lookup. Rewritten header maps are cloned, and body mutation
// errors return the supplied body with the current header value. Downstream
// group beta checks still run afterward so synthesized headers or provider
// overrides cannot bypass a block.

// AnthropicOutboundPolicyResult carries the rewritten body, headers, and beta
// filter set produced by enforcing Anthropic Fast Mode and 1M Context policies.
type AnthropicOutboundPolicyResult struct {
	Body      []byte
	Headers   http.Header
	FilterSet map[string]struct{}
}

// APIKeyFastModePolicy reads and normalizes the authenticated access
// snapshot's Fast policy. Nil context or unrecognized stored policy selects
// follow_request, letting normal client tier input remain authoritative for
// that Key.
func APIKeyFastModePolicy(ctx context.Context) string {
	if ctx == nil {
		return apikey.APIKeyFastModePolicyFollowRequest
	}
	access, _ := apikey.AccessSnapshotFromContext(ctx)
	raw := access.FastModePolicy()
	policy, ok := apikey.NormalizeAPIKeyFastModePolicy(strings.TrimSpace(raw))
	// Invalid stored policy text supplies no trusted override. Follow request input
	// so malformed configuration cannot silently force a different Fast decision.
	if !ok {
		return apikey.APIKeyFastModePolicyFollowRequest
	}
	return policy
}

// WithAPIKeyFastModePolicy binds a normalized Key Fast policy to a derived
// access context. Nil context becomes Background, and unrecognized policy text
// becomes follow_request before the apikey helper creates its value.
func WithAPIKeyFastModePolicy(ctx context.Context, policy string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, ok := apikey.NormalizeAPIKeyFastModePolicy(strings.TrimSpace(policy))
	// Invalid stored policy text supplies no trusted override. Follow request input
	// so malformed configuration cannot silently force a different Fast decision.
	if !ok {
		normalized = apikey.APIKeyFastModePolicyFollowRequest
	}
	return apikey.WithFastModePolicy(ctx, normalized)
}

// FastModePricingModel resolves the billing model used for Fast Mode pricing
// capability checks from the admitted RoutePlan in ctx, falling back to the
// trimmed caller-supplied model when no route plan is present. It never reads
// observability telemetry values from ctx.
func FastModePricingModel(ctx context.Context, fallback string) string {
	if ctx != nil {
		if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
			if model := routePlanBillingModel(plan, fallback); model != "" {
				return model
			}
		}
	}
	return strings.TrimSpace(fallback)
}

// routePlanBillingModel extracts the pricing lookup model from plan according to
// its configured BillingModelSource.
func routePlanBillingModel(plan routing.RoutePlan, fallback string) string {
	models := plan.Models()
	switch models.BillingModelSource {
	case routing.BillingModelSourceUpstream:
		if model := strings.TrimSpace(models.ProviderMappedModel); model != "" {
			return model
		}
		if model := strings.TrimSpace(fallback); model != "" {
			return model
		}
	case routing.BillingModelSourceRequested:
		if model := strings.TrimSpace(models.RequestedModel); model != "" {
			return model
		}
	case routing.BillingModelSourceGroupMapped:
		if model := strings.TrimSpace(models.GroupMappedModel); model != "" {
			return model
		}
	default:
		if model := strings.TrimSpace(models.GroupMappedModel); model != "" {
			return model
		}
		if model := strings.TrimSpace(models.RequestedModel); model != "" {
			return model
		}
	}
	return strings.TrimSpace(models.GroupMappedModel)
}

// SupportsFastMode checks service-tier pricing capability for the context's
// positive group ID and ingress pricing model. Missing context, resolver,
// group, or resolved price returns false, preventing forced Fast injection
// with absent capability evidence.
func SupportsFastMode(ctx context.Context, resolver *billing.PriceResolver, model string) bool {
	resolved := resolveFastModePricing(ctx, resolver, model)
	return resolved != nil && resolved.SupportsServiceTier
}

// resolveFastModePricing reads the effective price for the admitted group and
// ingress model. An absent context, group ID, or price resolver leaves pricing
// unavailable for forced acceleration.
func resolveFastModePricing(ctx context.Context, resolver *billing.PriceResolver, model string) *pricing.ResolvedPricing {
	if ctx == nil || resolver == nil {
		return nil
	}
	group, ok := requeststate.GroupFromContext(ctx)
	if !ok || group == nil || group.ID <= 0 {
		return nil
	}
	groupID := group.ID
	return resolver.Resolve(ctx, billing.PricingInput{
		Model:   FastModePricingModel(ctx, model),
		GroupID: &groupID,
	})
}

// SupportsAnthropicFastMode permits forced Fast capability for direct
// Anthropic API Key targets with compatible group pricing. Other credential
// types and missing targets return false, while SupportsFastMode supplies the
// model-price decision.
func SupportsAnthropicFastMode(ctx context.Context, resolver *billing.PriceResolver,

	provider *gatewayprovider.ExecutionProvider, model string,
) bool {
	return provider != nil && provider.View().IsAnthropic() && provider.Record.Type == capability.ProviderTypeAPIKey &&
		SupportsFastMode(ctx, resolver, model)
}

// addAnthropicBetaToken appends a missing beta token to the trimmed existing
// header. An already present token returns the original header, and blank
// header text produces the token alone.
func addAnthropicBetaToken(header, token string) string {
	if claude.ContainsBetaToken(header, token) {
		return header
	}
	header = strings.TrimSpace(header)
	if header == "" {
		return token
	}
	return header + "," + token
}

// EvaluateAnthropicBetaPolicy reads the admitted group's Anthropic Fast Mode
// and 1M Context policies from ctx and evaluates inbound beta headers together
// with optional body fast-speed signaling.
func EvaluateAnthropicBetaPolicy(ctx context.Context, header string, fastBodyRequested bool) claude.BetaPolicyResult {
	settings := GroupAnthropicSettings(ctx)
	return claude.EvaluateGroupBetaPolicy(claude.GroupBetaPolicy{
		FastPolicy:      settings.FastPolicy,
		Context1MPolicy: settings.Context1MPolicy,
	}, header, fastBodyRequested)
}

// CheckAnthropicBetaHeaderBlock validates a comma-separated resolved beta
// header against the admitted group's Fast Mode and 1M Context block policies.
func CheckAnthropicBetaHeaderBlock(ctx context.Context, betaHeader string) error {
	var tokens []string
	for token := range strings.SplitSeq(betaHeader, ",") {
		if trimmed := strings.TrimSpace(token); trimmed != "" {
			tokens = append(tokens, trimmed)
		}
	}
	return CheckAnthropicBetaTokensBlock(ctx, tokens)
}

// CheckAnthropicBetaTokensBlock validates resolved beta tokens against the
// admitted group's Fast Mode and 1M Context block policies.
func CheckAnthropicBetaTokensBlock(ctx context.Context, tokens []string) error {
	if len(tokens) == 0 {
		return nil
	}
	settings := GroupAnthropicSettings(ctx)
	//nolint:revive // CheckGroupBetaPolicyBlockForTokens returns a concrete pointer; returning a nil pointer directly would produce a non-nil error interface.
	if err := claude.CheckGroupBetaPolicyBlockForTokens(claude.GroupBetaPolicy{
		FastPolicy:      settings.FastPolicy,
		Context1MPolicy: settings.Context1MPolicy,
	}, tokens); err != nil {
		return err
	}
	return nil
}

// ApplyAnthropicOutboundPolicy enforces the admitted group's Anthropic Fast
// Mode and 1M Context policies (together with API Key Fast preferences) on
// outbound Anthropic Messages bodies and headers for both official and
// compatible channels. Group block and filter rules and API Key force-off apply
// regardless of provider platform, while forced Fast Mode injection remains
// gated by SupportsAnthropicFastMode.
//
// When API Key force-off applies, BetaFastMode is included in FilterSet so
// callers can also strip it from provider-level anthropic-beta overrides.
func ApplyAnthropicOutboundPolicy(
	ctx context.Context,
	resolver *billing.PriceResolver,
	provider *gatewayprovider.ExecutionProvider,
	model string,
	body []byte,
	headers http.Header,
) (AnthropicOutboundPolicyResult, error) {
	betaHeader, _ := joinAnthropicBetaHeaders(headers)
	policy := EvaluateAnthropicBetaPolicy(ctx, betaHeader, claude.HasFastSpeed(body))
	if policy.BlockErr != nil {
		return AnthropicOutboundPolicyResult{Body: body, Headers: headers}, policy.BlockErr
	}
	updatedBody, updatedHeaders, err := ApplyAnthropicFastMode(ctx, resolver, provider, model, body, headers)
	if err != nil {
		return AnthropicOutboundPolicyResult{Body: body, Headers: headers}, err
	}
	filterSet := policy.FilterSet
	if APIKeyFastModePolicy(ctx) == apikey.APIKeyFastModePolicyForceOff {
		if filterSet == nil {
			filterSet = map[string]struct{}{anthropic.BetaFastMode: {}}
		} else {
			filterSet = maps.Clone(filterSet)
			filterSet[anthropic.BetaFastMode] = struct{}{}
		}
	}
	if len(filterSet) > 0 {
		currentBeta, hasBeta := joinAnthropicBetaHeaders(updatedHeaders)
		if hasBeta {
			stripped := claude.StripBetaTokensWithSet(currentBeta, filterSet)
			if stripped != currentBeta {
				cloned := updatedHeaders.Clone()
				deleteAnthropicBetaHeaders(cloned)
				if stripped != "" {
					claude.SetHeaderRaw(cloned, "anthropic-beta", stripped)
				}
				updatedHeaders = cloned
			}
		}
	}
	return AnthropicOutboundPolicyResult{
		Body:      updatedBody,
		Headers:   updatedHeaders,
		FilterSet: filterSet,
	}, nil
}

// joinAnthropicBetaHeaders combines every case-insensitive anthropic-beta
// header value into one deterministic comma-separated string.
func joinAnthropicBetaHeaders(headers http.Header) (string, bool) {
	if len(headers) == 0 {
		return "", false
	}
	var keys []string
	for key := range headers {
		if strings.EqualFold(strings.TrimSpace(key), "anthropic-beta") {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return "", false
	}
	if len(keys) > 1 {
		slices.Sort(keys)
	}
	var parts []string
	for _, key := range keys {
		for _, value := range headers[key] {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
	}
	return strings.Join(parts, ","), true
}

// deleteAnthropicBetaHeaders removes every case-insensitive spelling of
// anthropic-beta from headers.
func deleteAnthropicBetaHeaders(headers http.Header) {
	claude.DeleteHeaderAllForms(headers, "anthropic-beta")
	for key := range headers {
		if strings.EqualFold(strings.TrimSpace(key), "anthropic-beta") {
			delete(headers, key)
		}
	}
}

// ApplyAnthropicFastMode resolves group and Key Fast policies and returns
// request bytes plus the header map used for forwarding. Group block rejects
// client fast requests, or Key force-on when the target supports Fast Mode,
// with BetaBlockedError; group filter or Key force-off removes fast speed and
// its beta token across both official Anthropic and compatible Messages targets.
//
// Enabling Fast Mode requires a direct Anthropic API Key target with group
// pricing support. Body speed and Fast beta token both count as client Fast
// requests, while group force_fast or Key force_on enables both signals unless
// overridden by Key force_off. Other beta values survive, header changes use a
// clone, and body-update errors return the supplied bytes.
func ApplyAnthropicFastMode(
	ctx context.Context, resolver *billing.PriceResolver,
	provider *gatewayprovider.ExecutionProvider,
	model string,
	body []byte,
	headers http.Header,
) ([]byte, http.Header, error) {
	groupPolicy := GroupAnthropicSettings(ctx).FastPolicy
	keyPolicy := APIKeyFastModePolicy(ctx)
	betaHeader, hasBeta := joinAnthropicBetaHeaders(headers)
	fastRequested := claude.HasFastSpeed(body) || claude.ContainsBetaToken(betaHeader, anthropic.BetaFastMode)

	if groupPolicy == routing.GroupAnthropicFastPolicyBlock {
		if fastRequested ||
			(keyPolicy == apikey.APIKeyFastModePolicyForceOn && SupportsAnthropicFastMode(ctx, resolver, provider, model)) {
			return body, headers, &claude.BetaBlockedError{Message: "beta feature " + anthropic.BetaFastMode + " is not allowed"}
		}
		return body, headers, nil
	}

	if groupPolicy == routing.GroupAnthropicFastPolicyFilter || keyPolicy == apikey.APIKeyFastModePolicyForceOff {
		updated := body
		if claude.HasFastSpeed(body) {
			var err error
			updated, err = sjson.DeleteBytes(body, "speed")
			if err != nil {
				return body, headers, fmt.Errorf("remove Claude fast speed: %w", err)
			}
		}
		if !hasBeta {
			return updated, headers, nil
		}
		// Keep the caller's header map intact while removing Fast beta signaling;
		// the returned body and cloned headers carry the strip decision together.
		cloned := headers.Clone()
		fastOnly := map[string]struct{}{anthropic.BetaFastMode: {}}
		stripped := claude.StripBetaTokensWithSet(betaHeader, fastOnly)
		deleteAnthropicBetaHeaders(cloned)
		if stripped != "" {
			claude.SetHeaderRaw(cloned, "anthropic-beta", stripped)
		}
		return updated, cloned, nil
	}

	if !SupportsAnthropicFastMode(ctx, resolver, provider, model) {
		return body, headers, nil
	}
	if headers == nil {
		headers = make(http.Header)
	}

	shouldFast := fastRequested ||
		groupPolicy == routing.GroupAnthropicFastPolicyForceFast ||
		keyPolicy == apikey.APIKeyFastModePolicyForceOn

	if shouldFast {
		updated, err := sjson.SetBytes(body, "speed", "fast")
		if err != nil {
			return body, headers, fmt.Errorf("set Claude fast speed: %w", err)
		}
		// Publish speed and its beta token together after speed encoding succeeds,
		// using cloned headers so caller-held request headers retain their existing values.
		cloned := headers.Clone()
		deleteAnthropicBetaHeaders(cloned)
		claude.SetHeaderRaw(cloned, "anthropic-beta", addAnthropicBetaToken(betaHeader, anthropic.BetaFastMode))
		return updated, cloned, nil
	}

	return body, headers, nil
}

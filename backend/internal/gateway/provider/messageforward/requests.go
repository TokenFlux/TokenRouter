package messageforward

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream/vertex"
)

// requests.go builds Messages and counting requests using model attributes,
// credentials, and selected endpoint policy.
// Messages attributes are applied to the final upstream model before choosing
// Anthropic or Vertex construction. Service accounts use provider project and
// location values, while ordinary builders receive request headers, beta
// filters, and fingerprint options.
//
// Relay selection validates a configured base before adding endpoint paths. An
// enabled empty custom base produces an error, and custom relays can receive an
// escaped provider proxy query. Request builders retain current attempt state
// in their callbacks so header assembly uses the successful beta evaluation
// already attached to the attempt. Counting shares those callbacks while
// selecting its own path and body preparation.

// buildRequest applies final-model parameters and selects the provider request
// builder. Anthropic service accounts use Vertex with deferred-tool cache
// controls stripped; other targets delegate prepared request and wire bytes to
// Anthropic.
func (r *Runtime) buildRequest(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, body []byte, token, tokenType, model string, stream, mimic bool) (*http.Request, []byte, error) {
	attributes, err := gatewayadapter.ResolveModelAttributes(ctx, target, model, r.dependencies.Attributes, "anthropic_messages")
	if err != nil {
		return nil, nil, err
	}
	body, _, err = gatewayadapter.PrepareNativeReplayWithResolution(
		ctx,
		target,
		attributes,
		body,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolAnthropicMessages,
	)
	if err != nil {
		return nil, nil, err
	}
	body, err = gatewayadapter.ApplyModelAttributeParameters(body, attributes)
	if err != nil {
		return nil, nil, err
	}
	body = stripAnthropicWireEffortIfMatched(ctx, target, body, model)
	// Apply group prompt-cache breakpoint and TTL policy after model attribute
	// rules when outer forwarding has not already executed this attempt's cache
	// pass.
	if state == nil || !state.CachePolicyApplied {
		body = gatewayadapter.ApplyAnthropicCachePolicy(ctx, target, body, gatewayadapter.AnthropicCachePolicyOptions{
			Origin:     gatewayadapter.AnthropicCacheOriginNative,
			Models:     []string{model},
			Resolution: &attributes,
		})
	}
	if target.Record.Platform == capability.PlatformAnthropic && target.Record.Type == capability.ProviderTypeServiceAccount {
		// Vertex preparation removes deferred-tool cache controls
		// before its builder sanitizes beta-dependent body fields,
		// keeping this service-account payload compatible with that
		// platform variant.
		body = anthropic.StripDeferredToolCacheControl(body)
		request, err := r.buildVertexRequest(ctx, output, target, body, token, model, stream)
		if err != nil {
			return nil, nil, err
		}
		// Vertex never forwards Fast Mode; strip speed from the returned wire
		// copy so partial stream usage cannot be billed at Fast rates.
		return request, stripTopLevelMessagesMemberBytes(body, "speed"), nil
	}
	return anthropic.BuildRequest(ctx, body, token, tokenType, model, stream, mimic, r.requestOptions(ctx, output, state, target, model, tokenType, mimic))
}

// buildVertexRequest delegates Vertex construction using current headers, beta
// policy, project, and model location. The selected provider supplies Vertex
// context, and callers send and close the returned request body.
func (r *Runtime) buildVertexRequest(ctx context.Context, output HTTPBoundary, target *gatewayadapter.ExecutionProvider, body []byte, token, model string, stream bool) (*http.Request, error) {
	var headers http.Header
	var beta string
	if output.RequestPresent() {
		headers = output.RequestHeaders()
		beta = anthropic.GetHeaderRaw(headers, "anthropic-beta")
	}
	return vertex.BuildAnthropicRequest(ctx, body, token, model, stream, vertex.AnthropicRequestOptions{
		ClientBeta: beta, ClientHeaders: headers, AllowedHeaders: anthropic.AllowedHeaders,
		Project: func() string {
			return gatewayadapter.ExecutionProtocolRecord(target).VertexProjectID(vertex.ServiceAccountProjectID)
		},
		Location: func(model string) string {
			return gatewayadapter.ExecutionProtocolRecord(target).VertexLocation(model)
		},
		Policy: func(ctx context.Context, header string) (map[string]struct{}, error) {
			policy := r.evaluateBeta(ctx, header, anthropic.HasFastSpeed(body))
			if policy.BlockErr != nil {
				return nil, policy.BlockErr
			}
			return anthropic.MergeDropSets(policy.FilterSet), nil
		},
		SanitizeBody: anthropic.SanitizeAnthropicBodyForBetaTokens,
		WireCasing:   anthropic.ResolveWireCasing,
		AddHeader:    anthropic.AddHeaderRaw,
		SetHeader:    anthropic.SetHeaderRaw,
		DeleteHeader: anthropic.DeleteHeaderAllForms,
		Debug: func(header http.Header, body []byte, fields map[string]string) {
			if r.dependencies.Debug != nil {
				r.dependencies.Debug.Snapshot("UPSTREAM_FORWARD_VERTEX_ANTHROPIC", header, body, fields)
			}
		},
	})
}

// buildPassthroughRequest applies model attributes before native API key
// request preparation. Nonempty provider base URLs are validated before the
// Messages suffix is added, and policy block errors propagate from
// construction.
func (r *Runtime) buildPassthroughRequest(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, body []byte, token string) (*http.Request, []byte, error) {
	model := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
	attributes, err := gatewayadapter.ResolveModelAttributes(ctx, target, model, r.dependencies.Attributes, "anthropic_messages")
	if err != nil {
		return nil, nil, err
	}
	body, _, err = gatewayadapter.PrepareNativeReplayWithResolution(
		ctx,
		target,
		attributes,
		body,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolAnthropicMessages,
	)
	if err != nil {
		return nil, nil, err
	}
	body, err = gatewayadapter.ApplyModelAttributeParameters(body, attributes)
	if err != nil {
		return nil, nil, err
	}
	body = stripAnthropicWireEffortIfMatched(ctx, target, body, model)
	// Enforce group prompt-cache breakpoint and TTL policy for direct
	// passthrough builders when not already applied by the outer passthrough flow.
	if state == nil || !state.CachePolicyApplied {
		body = gatewayadapter.ApplyAnthropicCachePolicy(ctx, target, body, gatewayadapter.AnthropicCachePolicyOptions{
			Origin:     gatewayadapter.AnthropicCacheOriginNative,
			Models:     []string{model},
			Resolution: &attributes,
		})
	}
	options := r.requestOptions(ctx, output, state, target, model, "apikey", false)
	options.URL = func() (string, error) {
		if base := target.View().GetBaseURL(); base != "" {
			validated, err := r.validateBaseURL(base)
			if err != nil {
				return "", err
			}
			return validated + "/v1/messages?beta=true", nil
		}
		return anthropic.ClaudeAPIURL, nil
	}
	options.OriginalPolicy = func(ctx context.Context, header, model string) (map[string]struct{}, error) {
		policy := r.evaluateBeta(ctx, header, anthropic.HasFastSpeed(body))
		if policy.BlockErr != nil {
			return nil, policy.BlockErr
		}
		return policy.FilterSet, nil
	}
	return anthropic.BuildRequestPassthrough(ctx, body, token, options)
}

// stripAnthropicWireEffortIfMatched removes output_config.effort from outbound
// Messages bytes when the provider enables effort_model_mapping_strip_effort
// and an effort-scoped model mapping matched the request.
func stripAnthropicWireEffortIfMatched(ctx context.Context, target *gatewayadapter.ExecutionProvider, body []byte, fallbackModel string) []byte {
	if target == nil || len(body) == 0 {
		return body
	}
	model := fallbackModel
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		if planned := plan.Models().GroupMappedModel; planned != "" {
			model = planned
		} else if requested := plan.Models().RequestedModel; requested != "" {
			model = requested
		}
	}
	if !gatewayadapter.ExecutionModelPolicy(target).ShouldStripWireEffort(ctx, model) {
		return body
	}
	return requeststate.StripWireReasoningEffort(body, protocol.ProtocolAnthropicMessages)
}

// buildCountRequest builds counting with shared request options and the
// selected passthrough mode. Token-path trc1 continuity envelopes are unpacked
// or stripped and group prompt-cache policy is applied when outer counting
// forwarding has not already run it; passthrough leaves EnforceLimit disabled
// so passive passthrough payloads stay unchanged and returns nil wire bytes
// beside its request while ordinary counting returns the upstream builder wire
// bytes.
func (r *Runtime) buildCountRequest(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, body []byte, token, tokenType, model string, mimic, passthrough bool) (*http.Request, []byte, error) {
	countModel := strings.TrimSpace(model)
	if countModel == "" {
		countModel = strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
	}
	var err error
	body, err = r.prepareNativeMessagesReplay(ctx, target, countModel, body)
	if err != nil {
		return nil, nil, err
	}
	// Apply group prompt-cache policy for API-key passthrough counting and
	// direct builder callers without re-running it on ordinary CountTokens calls
	// or signature retries where CachePolicy already ran.
	if state == nil || !state.CachePolicyApplied {
		if state != nil {
			state.CachePolicyApplied = true
		}
		body = gatewayadapter.ApplyAnthropicCachePolicy(ctx, target, body, gatewayadapter.AnthropicCachePolicyOptions{
			Origin:       gatewayadapter.AnthropicCacheOriginNative,
			Models:       []string{countModel},
			EnforceLimit: !passthrough,
		})
	}
	if passthrough {
		options := r.countOptions(ctx, output, state, target, "", "apikey", false, true)
		options.OriginalPolicy = func(ctx context.Context, header, model string) (map[string]struct{}, error) {
			policy := r.evaluateBeta(ctx, header, anthropic.HasFastSpeed(body))
			if policy.BlockErr != nil {
				return nil, policy.BlockErr
			}
			return policy.FilterSet, nil
		}
		request, err := anthropic.BuildCountTokensRequestPassthrough(ctx, body, token, options)
		return request, nil, err
	}
	clientBeta := ""
	if output.RequestPresent() {
		clientBeta = output.RequestHeaders().Get("anthropic-beta")
	}
	policy := r.evaluateBeta(ctx, clientBeta, anthropic.HasFastSpeed(body))
	if policy.BlockErr != nil {
		return nil, nil, policy.BlockErr
	}
	if state != nil {
		state.BetaEvaluated = true
		state.BetaFilters = policy.FilterSet
		if state.BetaFilters == nil {
			state.BetaFilters = map[string]struct{}{}
		}
	}
	options := r.countOptions(ctx, output, state, target, model, tokenType, mimic, false)
	return anthropic.BuildCountTokensRequest(ctx, body, token, tokenType, model, mimic, options)
}

// prepareNativeMessagesReplay resolves target attributes for model and unpacks
// or strips token-path trc1 continuity envelopes in a native Anthropic Messages
// payload. Payloads lacking a token-path trc1 carrier return body byte-for-byte
// unchanged without allocating a rewritten request buffer.
func (r *Runtime) prepareNativeMessagesReplay(
	ctx context.Context,
	target *gatewayadapter.ExecutionProvider,
	model string,
	body []byte,
) ([]byte, error) {
	rewritten, _, err := gatewayadapter.PrepareNativeReplay(
		ctx,
		target,
		model,
		body,
		r.dependencies.Attributes,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolAnthropicMessages,
	)
	return rewritten, err
}

// requestOptions captures target, HTTP adapter, and attempt state for Anthropic
// builders. Callbacks read current settings, reuse evaluated beta filters, and
// retain optional fingerprint and debug services through synchronous
// preparation.
func (r *Runtime) requestOptions(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, model, tokenType string, mimic bool) anthropic.RequestOptions {
	options := anthropic.RequestOptions{
		InjectAPIKeyBeta: r.options.InjectAPIKeyBeta,
		ProviderID:       target.Record.ID,
		OAuth:            target.View().IsOAuth(),
		AccountUUID:      target.View().GetExtraString("account_uuid"),
		MaskSession:      target.View().IsSessionIDMaskingEnabled(),
		APIKeyBearer:     gatewayadapter.ExecutionProtocolRecord(target).GetAnthropicAPIKeyAuthScheme() == provider.AnthropicAPIKeyAuthSchemeAuthorizationBearer,
		ClientHeaders:    output.RequestHeaders(),
		ApplyOverrides: func(headers http.Header) {
			gatewayadapter.ApplyExecutionHeadersWithModel(ctx, target, model, headers)
		},
	}
	if r.dependencies.Fingerprint != nil {
		options.Fingerprint = r.dependencies.Fingerprint
	}
	options.URL = func() (string, error) {
		return r.requestURL(target, false, false)
	}
	options.FastMode = func(ctx context.Context, body []byte, headers http.Header) ([]byte, http.Header, error) {
		return gatewayadapter.ApplyAnthropicFastMode(ctx, r.dependencies.Prices, target, model, body, headers)
	}
	options.Forwarding = func(ctx context.Context) (bool, bool) {
		if r.dependencies.Settings == nil {
			return true, false
		}
		fingerprint, mimic, _ := r.dependencies.Settings.GetGatewayForwardingSettings(ctx)
		return fingerprint, mimic
	}
	options.FilterSet = func(ctx context.Context) map[string]struct{} {
		return r.betaFilters(ctx, state)
	}
	options.BetaOverride = func() (string, bool) {
		return gatewayadapter.BindExecutionHeaderValueWithModel(ctx, target, model)("anthropic-beta")
	}
	options.CheckFinalBeta = func(ctx context.Context, betaHeader string) error {
		var tokens []string
		for token := range strings.SplitSeq(betaHeader, ",") {
			if trimmed := strings.TrimSpace(token); trimmed != "" {
				tokens = append(tokens, trimmed)
			}
		}
		//nolint:revive // checkBetaTokens returns a concrete pointer; returning a nil pointer directly would produce a non-nil error interface.
		if err := r.checkBetaTokens(ctx, tokens); err != nil {
			return err
		}
		return nil
	}
	options.Debug = func(req *http.Request, body []byte, fields map[string]string) {
		if r.dependencies.Debug != nil {
			r.dependencies.Debug.Snapshot("UPSTREAM_FORWARD", req.Header, body, fields)
		}
	}
	options.Capture = func(req *http.Request, body []byte) {
		if r.dependencies.Debug == nil {
			return
		}
		retain := output.Present() && tokenType == "oauth"
		line := r.dependencies.Debug.Capture(req, body, target, tokenType, mimic, retain)
		if retain {
			state.MimicDebug = line
		}
	}
	return options
}

// requestURL selects the Messages or counting endpoint and validates any
// provider relay. API key bases use the dedicated endpoint suffix, and enabled
// empty custom bases return an error.
//
// The custom-base path removes trailing slashes before adding the endpoint and
// beta query. An attached provider proxy is escaped as one query value so its
// URL separators stay inside that relay parameter. Branches permitting an
// absent configured base retain the corresponding built-in endpoint.
func (r *Runtime) requestURL(target *gatewayadapter.ExecutionProvider, count, passthrough bool) (string, error) {
	endpoint, path := anthropic.ClaudeAPIURL, "/v1/messages"
	if count {
		endpoint, path = anthropic.ClaudeAPICountTokensURL, "/v1/messages/count_tokens"
	}
	if target.Record.Type == capability.ProviderTypeAPIKey || (count && passthrough) {
		if base := target.View().GetBaseURL(); base != "" {
			validated, err := r.validateBaseURL(base)
			if err != nil {
				return "", err
			}
			endpoint = validated + path + "?beta=true"
		}
	} else if target.View().IsCustomBaseURLEnabled() {
		custom := target.View().GetCustomBaseURL()
		if custom == "" {
			return "", fmt.Errorf("custom_base_url is enabled but not configured for provider %d", target.Record.ID)
		}
		validated, err := r.validateBaseURL(custom)
		if err != nil {
			return "", err
		}
		endpoint = strings.TrimRight(validated, "/") + path + "?beta=true"
		if target.Record.ProxyID != nil && target.Record.Proxy != nil {
			if proxy := target.Record.Proxy.URL(); proxy != "" {
				// Escape the attached proxy URL as one query
				// value so its own separators do not become
				// additional relay request parameters.
				endpoint += "&proxy=" + url.QueryEscape(proxy)
			}
		}
	}
	return endpoint, nil
}

// countOptions derives shared Anthropic options and substitutes the counting
// endpoint callback. Output, provider, and attempt state remain borrowed until
// request construction finishes, and passthrough affects the selected URL
// branch.
func (r *Runtime) countOptions(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, model, tokenType string, mimic, passthrough bool) anthropic.RequestOptions {
	options := r.requestOptions(ctx, output, state, target, model, tokenType, mimic)
	options.URL = func() (string, error) { return r.requestURL(target, true, passthrough) }
	return options
}

// checkBetaTokens returns the block error for resolved tokens under the
// admitted group's Anthropic beta policy. Empty token input returns nil while
// construction continues its remaining beta rules.
func (r *Runtime) checkBetaTokens(ctx context.Context, tokens []string) *anthropic.BetaBlockedError {
	if len(tokens) == 0 {
		return nil
	}
	settings := gatewayadapter.GroupAnthropicSettings(ctx)
	return anthropic.CheckGroupBetaPolicyBlockForTokens(anthropic.GroupBetaPolicy{
		FastPolicy:      settings.FastPolicy,
		Context1MPolicy: settings.Context1MPolicy,
	}, tokens)
}

package exchange

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/compact"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	gatewayresponses "github.com/TokenFlux/TokenRouter/internal/gateway/provider/responses"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_passthrough_execution_ports.go binds Responses passthrough execution
// to HTTP policy, recovery and response state.
// Passthrough preparation applies required model, credential and compatibility
// policy while retaining raw request bytes for the selected provider.
// Request-local alias and fingerprint state follows the body adopted by the
// runner, and synchronous HTTP output uses the same provider and error
// observations.
//
// Rejected-field recovery separates body deduplication from retry allowance:
// each provider attempt starts a new body history, while states on one Gin
// request reuse a shared budget. That budget is initialized by the sequential
// request runner and later protected by the upstream retry types. Compact,
// Agent Identity and field repairs remain distinct recovery decisions.
// The output sink records turn-state provenance only while response metadata
// remains applicable. The runner owns each body across retries and final output.

// openAIResponsesRejectedFieldRetryBudgetContextKey identifies the request-wide repair allowance
// reused by per-provider body-deduplication states during passthrough recovery.
const openAIResponsesRejectedFieldRetryBudgetContextKey = "openai_responses_rejected_field_retry_budget"

// Interface assertion confirms openAIPassthroughExecutionAdapter satisfies PassthroughPorts.
var _ gatewayresponses.PassthroughPorts = (*openAIPassthroughExecutionAdapter)(nil)

// openAIPassthroughExecutionAdapter binds passthrough Responses execution to
// shared text attempt services.
type openAIPassthroughExecutionAdapter struct {
	// openAIMessagesExecutionAdapter shares provider, HTTP state and services
	// with this passthrough call until its synchronous response handling finishes.
	*openAIMessagesExecutionAdapter
}

// ForwardModel applies Compact model configuration before ordinary single-hop
// upstream model policy. A nonempty Compact executor result wins; when
// unavailable or empty, the provider model helper resolves the supplied model
// and Compact flag.
func (p *openAIPassthroughExecutionAdapter) ForwardModel(model string, compact bool) string {
	if compact && p.s.Compact != nil {
		if configured := p.s.Compact.ResolveModel(p.provider, model); configured != "" {
			return configured
		}
	}
	// An absent executor override still leaves the provider's own Compact mapping
	// applicable. Resolve through its model policy to retain dedicated mapping
	// and raw-Chat normalization order.
	policy := gatewayadapter.ExecutionModelPolicy(p.provider)
	if p.c != nil && p.c.Request != nil {
		policy = policy.WithContext(p.c.Request.Context())
	}
	return policy.OpenAIUpstream(model, compact)
}

// MergeToolNames merges this preparation's reverse aliases into request-local
// Codex tool state.
func (p *openAIPassthroughExecutionAdapter) MergeToolNames(value map[string]string) {
	gatewayhttp.MergeCodexToolNameReverse(p.c, value)
}

// ApplyFastPass applies the selected provider's fast-tier policy to prepared
// passthrough bytes. A BlockedError writes the dedicated heartbeat-aware
// rejection, and the runner returns the error before entering its upstream
// exchange loop.
func (p *openAIPassthroughExecutionAdapter) ApplyFastPass(ctx context.Context, model string, body []byte) ([]byte, error) {
	updated, err := tierpolicy.ApplyBody(body, p.s.FastPolicy.Input(ctx, p.provider, model))
	if blocked, ok := errors.AsType[*tierpolicy.BlockedError](err); ok {
		gatewayhttp.WriteFastPolicyBlockedResponse(p.c, blocked)
	}
	return updated, err
}

// ImageIntent resolves passthrough image intent from canonical input, policy
// and current attempt bytes. The invalidated flag permits the shared resolver
// to reconsider mapped intent without replacing the original canonical cache
// decision.
func (p *openAIPassthroughExecutionAdapter) ImageIntent(model string, canonical []byte, policy string, body []byte, invalidated bool) bool {
	return ResolveOpenAIPassthroughImageIntent(p.c, model, canonical, policy, body, invalidated, modelinput.ImageIntent().IsImageGenerationIntent)
}

// WarnTimeoutHeaders logs recognized inbound timeout headers and their
// configured forwarding policy. Missing HTTP request state or matching headers
// produces no warning; the request builder separately applies the actual
// header filtering decision.
func (p *openAIPassthroughExecutionAdapter) WarnTimeoutHeaders(ctx context.Context) {
	if p.c == nil || p.c.Request == nil {
		return
	}
	if h := collectOpenAIPassthroughTimeoutHeaders(p.c.Request.Header); len(h) > 0 {
		log := logging.FromContext(ctx).With(zap.String("component", "service.openai_gateway"), zap.Int64("provider_id", p.provider.Record.ID), zap.Strings("timeout_headers", h))
		if p.s.Requests.AllowTimeoutHeaders() {
			log.Warn("OpenAI passthrough is forwarding timeout headers as configured; the upstream may end the stream early")
		} else {
			log.Warn("OpenAI passthrough detected timeout headers and will filter them as configured to reduce early stream termination")
		}
	}
}

// AccessToken resolves execution credentials for the selected passthrough
// provider record.
func (p *openAIPassthroughExecutionAdapter) AccessToken(ctx context.Context) (string, error) {
	token, _, err := p.s.Requests.Credentials.Resolve(ctx, gatewayadapter.ExecutionRecord(p.provider))
	return token, err
}

// UpstreamModelObserved records the currently prepared upstream model in
// request Ops metadata.
func (p *openAIPassthroughExecutionAdapter) UpstreamModelObserved(model string) {
	gatewayhttp.SetOpsUpstreamModel(p.c, model)
}

// BuildPass constructs the prepared raw passthrough request with token and TLS
// matches. It uses this attempt's live HTTP state for header and identity
// policy; construction errors return before SendPass can open a response.
func (p *openAIPassthroughExecutionAdapter) BuildPass(ctx context.Context, body []byte, token string) (*http.Request, error) {
	return p.s.Requests.BuildPassthrough(ctx, p.c, p.provider, body, token, p.tls...)
}

// CompactRetry delegates Compact model-recovery preparation using this
// provider, request and prior-retry flag. The shared Compact executor returns
// repaired bytes/model and eligibility; RunPassthrough owns the subsequent
// retry ordering and its response cleanup.
func (p *openAIPassthroughExecutionAdapter) CompactRetry(model string, body []byte, status int, message string, payload []byte, tried bool) ([]byte, string, bool) {
	return p.s.Compact.Prepare(p.c, p.provider, model, body, status, message, payload, tried)
}

// CompactObserved records the Compact recovery response through the shared
// executor with passthrough observation enabled.
func (p *openAIPassthroughExecutionAdapter) CompactObserved(r *http.Response, body []byte, message string) {
	p.s.Compact.Observe(p.c, p.provider, r, body, message, true)
}

// Sink binds passthrough header ownership to actual response metadata application.
// A heartbeat may already have committed the client response before upstream
// headers arrive; those undelivered values must not replace the remembered provider.
func (p *openAIPassthroughExecutionAdapter) Sink() upstream.OutputSink {
	sink := gatewayhttp.NewResponseSink(p.c)
	sink.HeadersApplied = func(headers http.Header) {
		if gatewayhttp.ExtractCodexTurnState(headers) != "" {
			p.s.Requests.Turns.Commit(p.c, p.provider, headers)
		}
	}
	return sink
}

// CompactFromSignal delegates recovery from a Compact read failure with the
// prior-retry guard and current response. The shared executor chooses repaired
// bytes/model; the passthrough runner performs the next exchange and owns
// response cleanup.
func (p *openAIPassthroughExecutionAdapter) CompactFromSignal(model string, body []byte, err error, tried bool, r *http.Response) ([]byte, string, bool) {
	return p.s.Compact.ApplySignal(p.c, p.provider, model, body, err, tried, r)
}

// BindOwner delegates response-provider and HTTP-owner binding for the
// selected request group. The shared binder logs storage failures and
// continues handling, using the configured response TTL and currently
// authenticated request ownership.
func (p *openAIPassthroughExecutionAdapter) BindOwner(ctx context.Context, id string) {
	p.s.Output.BindResponseProvider(ctx, p.c, p.provider, id)
}

// ObservedServiceTier reads this request's observed upstream service tier for
// result capture.
func (p *openAIPassthroughExecutionAdapter) ObservedServiceTier() string {
	return gatewayhttp.ObservedUpstreamResponseServiceTier(p.c)
}

// openAIRequestGroup returns the group attached to the current Gin API-key
// value. Missing context, absent or differently typed key, or a nil key
// returns nil; the returned group remains borrowed from that request key.
func openAIRequestGroup(c *gin.Context) *routing.Group {
	if c == nil {
		return nil
	}
	v, ok := c.Get("api_key")
	if !ok {
		return nil
	}
	key, ok := v.(*apikey.APIKey)
	if !ok || key == nil {
		return nil
	}
	return key.Group
}

// openAIResponsesRejectedFieldRetryStateForRequest creates fresh body
// deduplication state with a request-shared field-repair budget. It reuses a
// correctly typed budget from Gin or installs a new one when unavailable; nil
// contexts receive a fresh budget for this call.
//
// Callers initialize states sequentially for one HTTP request, because the
// context lookup and budget publication are separate operations. The upstream
// state and budget implement their own locking after construction. Distinct
// provider states can therefore admit the same transformed body while
// consuming one combined request allowance, and each state remembers its own
// supplied initial body.
func openAIResponsesRejectedFieldRetryStateForRequest(c *gin.Context, initialBody []byte) *openai.ResponsesRejectedFieldRetryState {
	var budget *openai.ResponsesRejectedFieldRetryBudget
	if c != nil {
		if existing, ok := c.Get(openAIResponsesRejectedFieldRetryBudgetContextKey); ok {
			budget, _ = existing.(*openai.ResponsesRejectedFieldRetryBudget)
		}
	}
	// A fresh provider state needs local body history but shares the request
	// allowance; sequential initialization prevents installing competing budget handles in Gin.
	if budget == nil {
		budget = &openai.ResponsesRejectedFieldRetryBudget{}
		if c != nil {
			c.Set(openAIResponsesRejectedFieldRetryBudgetContextKey, budget)
		}
	}
	return openai.NewOpenAIResponsesRejectedFieldRetryStateWithBudget(initialBody, budget)
}

// ModelAttributes resolves final passthrough capabilities before permission
// checks and billing. The selected provider retains the resolution for later
// image-tool identity selection within the same request snapshot.
func (p *openAIPassthroughExecutionAdapter) ModelAttributes(ctx context.Context, model string) (modelrules.Resolution, error) {
	result, err := gatewayadapter.ResolveModelAttributes(ctx, p.provider, model, p.s.modelAttributes(), "openai_responses")
	if err == nil {
		p.provider.Capabilities = &result
	} else {
		gatewayhttp.WriteOpenAIModelAttributeError(p.c, err, p.c.Writer.Written())
	}
	return result, err
}

// PrepareNativeResponsesReplay unpacks matching trc1 continuity envelopes or
// strips incompatible items on native HTTP Responses passthrough. Carrier-free
// payloads return body unchanged without resolving model catalog attributes.
func (p *openAIPassthroughExecutionAdapter) PrepareNativeResponsesReplay(ctx context.Context, model string, body []byte) ([]byte, error) {
	if p == nil {
		return body, nil
	}
	ctx = p.resolveContext(ctx)
	rewritten, _, err := modelinput.PrepareNativeReplay(
		ctx,
		p.provider,
		model,
		body,
		p.s.modelAttributes(),
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIResponses,
	)
	return rewritten, err
}

// resolveContext returns ctx when non-nil for downstream attribute and replay
// lookups. When ctx is nil, it falls back to the inbound Gin HTTP request
// context or context.Background if no request is attached.
func (p *openAIPassthroughExecutionAdapter) resolveContext(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	if p != nil && p.c != nil && p.c.Request != nil {
		return p.c.Request.Context()
	}
	return context.Background()
}

// AdaptClientTools lowers unsupported client tools via convert.AdaptResponsesTools
// and publishes the resulting ToolMap on success. Validation or collision errors
// write a local HTTP 400 invalid_request_error on tools and return a
// MODEL_CAPABILITY_UNSUPPORTED error so failover and health penalties are skipped.
func (p *openAIPassthroughExecutionAdapter) AdaptClientTools(ctx context.Context, model string, body []byte) ([]byte, error) {
	gatewayhttp.ClearOpenAIResponsesClientToolMap(p.c)
	dialect := p.resolveClientToolDialect(ctx, model, body)
	if !convert.NeedsResponsesToolAdaptation(dialect, body, nil) {
		return body, nil
	}
	updated, toolMap, losses, err := convert.AdaptResponsesTools(body, dialect, nil)
	if err != nil {
		gatewayhttp.SetOpsUpstreamError(p.c, http.StatusBadRequest, err.Error(), "")
		gatewayhttp.MarkResponseCommitted(p.c)
		gatewayhttp.WriteOpenAIForwardRejection(p.c, http.StatusBadRequest, "invalid_request_error", err.Error(), "tools")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}
	reqCtx := p.resolveContext(ctx)
	if len(losses) > 0 {
		logging.FromContext(reqCtx).Debug(
			"gateway.openai_passthrough_tool_adaptation_losses",
			zap.Int64("provider_id", p.provider.Record.ID),
			zap.String("model", model),
			zap.Int("loss_count", len(losses)),
		)
	}
	upstream.ObserveToolAdaptedConversion(
		reqCtx,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIResponses,
		dialect,
		toolMap,
		losses,
	)
	// Publish the active ToolMap only after lowering succeeds so response
	// restoration matches the outgoing request bytes adopted by RunPassthrough.
	gatewayhttp.SetOpenAIResponsesClientToolMap(p.c, toolMap)
	return updated, nil
}

// resolveClientToolDialect constructs the target convert.Dialect for passthrough
// client-tool lowering. Catalog lookup failures fall back to zero resolution so
// subsequent ModelAttributes admission retains ownership of model-lookup errors.
func (p *openAIPassthroughExecutionAdapter) resolveClientToolDialect(ctx context.Context, model string, body []byte) ir.Dialect {
	reqCtx := p.resolveContext(ctx)
	// Fall back to a zero resolution when catalog lookup fails here so downstream
	// ModelAttributes admission keeps ownership of reporting invalid model errors.
	res, err := gatewayadapter.ResolveModelAttributes(reqCtx, p.provider, model, p.s.modelAttributes(), "openai_responses")
	if err != nil {
		res = modelrules.Resolution{}
	} else {
		res = res.ForRequest(modelinput.ModelRequestState(body))
	}
	return modelinput.ConversionDialect(reqCtx, p.provider, res, protocol.ProtocolOpenAIResponses)
}

// RejectInstructions records the local rejection before writing the public error.
func (p *openAIPassthroughExecutionAdapter) RejectInstructions(ctx context.Context, model, reason string, body []byte) {
	gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
	logOpenAIPassthroughInstructionsRejected(ctx, p.c, p.provider, model, reason, body)
	gatewayhttp.WriteOpenAIForwardRejection(p.c, 403, "forbidden_error", "OpenAI codex passthrough requires a non-empty instructions field", "")
}

// RejectImages keeps a denied tool outside the upstream error metrics.
func (p *openAIPassthroughExecutionAdapter) RejectImages() {
	gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
	gatewayhttp.WriteOpenAIForwardRejection(p.c, 403, "permission_error", gatewayimage.ImageGenerationPermissionMessage, "")
}

// ApplyCodexIdentity stages only the IDs used to rewrite the outgoing body.
// Compact clears any prior provider's staged IDs but sends no fingerprint.
func (p *openAIPassthroughExecutionAdapter) ApplyCodexIdentity(body []byte, compact bool) ([]byte, error) {
	namespace := provideradapter.CodexIdentityNamespace(gatewayhttp.CodexIdentityRecord(p.c, p.provider.View()))
	updated, changed, err := openai.ApplyCodexProviderIdentityClientMetadataRaw(body, namespace, gatewayhttp.APIKeyIDFromContext(p.c))
	if err != nil {
		return nil, err
	}
	if changed {
		body = updated
	}
	gatewayhttp.StageCodexFingerprintIDs(p.c, nil)
	if compact {
		return body, nil
	}
	var headers http.Header
	if p.c != nil && p.c.Request != nil {
		headers = p.c.Request.Header
	}
	ids := provideradapter.CodexFingerprintIDsFromRequest(p.provider.View(), headers)
	if ids != nil {
		updated, changed, err = openai.ApplyCodexFingerprintClientMetadataRaw(body, ids)
		if err != nil {
			return nil, err
		}
		if changed {
			body = updated
		}
	}
	gatewayhttp.StageCodexFingerprintIDs(p.c, ids)
	return body, nil
}

// ImageBilling validates the selected model before any billable exchange.
func (p *openAIPassthroughExecutionAdapter) ImageBilling(body []byte) (gatewayimage.OpenAIResponsesImageBillingConfig, error) {
	v, err := modelinput.ResolveResponsesImageBilling(p.c.Request.Context(), p.provider, body, p.s.modelAttributes())
	if err != nil {
		gatewayhttp.WriteOpenAIModelAttributeError(p.c, err, p.c.Writer.Written())
	}
	return v, err
}

// StartPassthrough marks dispatch only after successful credential resolution
// and retains the repair budget across provider changes.
func (p *openAIPassthroughExecutionAdapter) StartPassthrough(body []byte) *openai.ResponsesRejectedFieldRetryState {
	if p.c != nil {
		p.c.Set("openai_passthrough", true)
	}
	return openAIResponsesRejectedFieldRetryStateForRequest(p.c, body)
}

// PassthroughFailure applies the same failover and presentation policy to
// original HTTP errors and synthetic Compact signals.
func (p *openAIPassthroughExecutionAdapter) PassthroughFailure(ctx context.Context, r *http.Response, body, payload []byte) error {
	if shouldFailoverOpenAIPassthroughResponse(p.provider, r.StatusCode, payload) {
		return p.s.Output.PassthroughFailoverError(ctx, r, p.c, p.provider, body, payload)
	}
	return p.s.Output.PassthroughError(ctx, r, p.c, p.provider, body, payload)
}

func (p *openAIPassthroughExecutionAdapter) CompactFailure(ctx context.Context, r *http.Response, body []byte, signal *compact.Failure) error {
	resp, payload := gatewayhttp.CompactFallbackErrorResponse(r, signal)
	return p.PassthroughFailure(ctx, resp, body, payload)
}

// ResponseOptions restores adapted tools before the first response read.
func (p *openAIPassthroughExecutionAdapter) ResponseOptions(ctx context.Context, r *http.Response) openai.PassthroughOptions {
	if toolMap, ok := gatewayhttp.OpenAIResponsesClientToolMap(p.c); ok && openai.IsEventStreamResponse(r.Header) {
		limit := gatewayhttp.OpenAIResponseDefaultMaxLineSize
		if p.s.Output != nil && p.s.Output.Options.MaxLineSize > 0 {
			limit = p.s.Output.Options.MaxLineSize
		}
		// Restore lowered client-tool SSE events through convert.NewResponsesToolStream
		// while retaining closure of the underlying HTTP response body on Close.
		r.Body = upstream.NewResponsesToolStreamBody(r.Body, toolMap, limit)
	}
	return p.s.Output.PassthroughOptions(ctx, p.c, p.provider)
}

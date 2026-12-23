package exchange

import (
	"context"
	"errors"
	"net/http"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/chat"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_raw_chat_ports.go binds raw Chat execution to platform policy and
// Grok retry observations.
// Native Chat execution applies fast-tier, Grok image/cache/effort and Ollama
// compatibility policies before sending one selected provider request. The raw
// adapter reuses fallback services for credentials and observations, while
// Grok health and retry metadata remain platform-specific inputs to the shared
// runner.
//
// GrokFailover combines the retry helper's eligibility with the health
// decision's same-provider permission, so either can enable retry.
// Request-scoped transience follows the narrower metadata-eligible HTTP 429
// condition. Delay, deadline and cap still come from the retry metadata, and
// the returned headers are copied for the outer loop. The runner separately
// enforces output commitment and its request-wide budget before another
// attempt can use those values.

// openAIRawChatAdapter binds native Chat execution to shared fallback attempt
// services.
type openAIRawChatAdapter struct {
	// openAIRawFallbackAdapter shares credentials, request state and response
	// services with the native Chat runner for the current selected provider.
	*openAIRawFallbackAdapter
}

// Profile describes this selected provider and its Grok OAuth mode.
func (p *openAIRawChatAdapter) Profile() gatewayprovider.MessagesProfile {
	return gatewayprovider.MessagesProfile{Profile: openAIForwardProfile(p.provider), ID: p.provider.Record.ID, GrokOAuth: p.provider.View().IsGrokOAuth()}
}

// Error writes a committed Chat rejection for this provider attempt.
func (p *openAIRawChatAdapter) Error(status int, kind, message string) {
	gatewayhttp.WriteForwardChatError(p.c, status, kind, message)
}

// FastRaw applies the provider fast-tier policy to the outgoing native Chat
// body. A BlockedError marks local business limitation and writes a committed
// permission error; the runner stops before upstream sending on that returned
// error.
func (p *openAIRawChatAdapter) FastRaw(ctx context.Context, m string, b []byte) ([]byte, error) {
	if err := modelinput.CheckNativeChatFunctionTools(ctx, p.provider, m); err != nil {
		gatewayhttp.WriteForwardChatError(p.c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	updated, err := tierpolicy.ApplyBody(b, p.s.FastPolicy.Input(ctx, p.provider, m))
	if blocked, ok := errors.AsType[*tierpolicy.BlockedError](err); ok {
		gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		gatewayhttp.WriteForwardChatError(p.c, http.StatusForbidden, "permission_error", blocked.Message)
	}
	return updated, err
}

// RawCredential resolves the selected provider's credential and
// credential-kind through the request budget and observer. Resolution errors
// reach the raw runner before sending; the provider service owns credential
// refresh and any recovery decisions.
func (p *openAIRawChatAdapter) RawCredential(ctx context.Context) (string, string, error) {
	return p.s.Credentials.Resolve(ctx, gatewayhttp.RequestCredentialBudget(p.c), gatewayhttp.CredentialObserver{Context: p.c}, p.provider)
}

// BridgeImages delegates Grok Composer image description and returns its body,
// observed usage and applicability. A nonfailover error writes Chat 502 while
// the writer is still available; a typed failover error remains with the
// runner for recovery.
func (p *openAIRawChatAdapter) BridgeImages(ctx context.Context, b []byte, key string) ([]byte, openai.ForwardUsage, bool, error) {
	updated, usage, changed, err := p.s.Grok.BridgeComposerImages(ctx, p.c, p.provider, b, key)
	var failover *failover.UpstreamFailoverError
	// A nonrecoverable image-preflight failure needs a client rejection while
	// the response remains unwritten; typed failover stays available to the provider loop.
	if err != nil && !errors.As(err, &failover) && p.c != nil && p.c.Writer != nil && !p.c.Writer.Written() {
		gatewayhttp.WriteForwardChatError(p.c, http.StatusBadGateway, "upstream_error", err.Error())
	}
	return updated, usage, changed, err
}

// GrokEffort resolves model attributes for the selected Chat provider and
// supplies them to the Grok body codec. Resolution and normalization errors
// reach the runner; attribute data for this normalization comes from that
// resolved model.
func (p *openAIRawChatAdapter) GrokEffort(b []byte, m string) ([]byte, error) {
	result, err := gatewayprovider.ResolveModelAttributes(p.c.Request.Context(), p.provider, m, p.s.modelAttributes(), "openai_chat_completions")
	if err != nil {
		return nil, err
	}
	codec := grok.GrokBodyCodec()
	codec.Attributes = func(string) modelcatalog.Attributes { return result.Attributes }
	return codec.NormalizeGrokChatReasoningEffort(b, m)
}

// OllamaBody applies request repairs for recognized Ollama Cloud API-key Chat
// targets.
func (p *openAIRawChatAdapter) OllamaBody(b []byte) []byte {
	return chat.ApplyOllamaCloudRawChatCompletionsRequest(p.provider, b)
}

// RawTarget resolves the selected provider's native Chat Completions endpoint
// URL.
func (p *openAIRawChatAdapter) RawTarget() (string, error) {
	return p.s.Requests.RawChatURL(p.provider)
}

// UserAgent reads the provider's configured OpenAI-compatible User-Agent for
// native Chat.
func (p *openAIRawChatAdapter) UserAgent() string { return p.provider.View().GetOpenAIUserAgent() }

// SendRaw resets model observation before sending the prepared native Chat
// request. It supplies this attempt's provider and TLS matches to SendChat;
// the runner closes a successful response body after reading or error
// handling.
func (p *openAIRawChatAdapter) SendRaw(ctx context.Context, url string, b []byte, stream bool, key, ua, identity string) (*http.Response, error) {
	gatewayhttp.ResetResponseModel(p.c)
	return p.s.Requests.SendChat(ctx, p.c, p.provider, url, b, stream, key, ua, identity, p.tls...)
}

// ChatErrorResponse delegates native Chat HTTP rejection handling and converts
// its returned result. The runner retains response cleanup and treats any
// failover error separately from final protocol output already written by the
// handler.
func (p *openAIRawChatAdapter) ChatErrorResponse(r *http.Response, m string) (*gatewayexecution.Observation, error) {
	v, e := p.s.chatError(r, p.c, p.provider, m)
	return v.DetachUsage(), e
}

// RawOptions binds raw Chat response reading to this provider and request. The
// runner owns response closure and keeps response headers and Gin state
// available until observations, provider-specific transforms and synchronous
// error output finish.
func (p *openAIRawChatAdapter) RawOptions(r *http.Response, billing, model string, tier *string) upstreamopenai.RawResponseOptions {
	return p.s.Output.RawOptions(p.c, r, p.provider, billing, model, tier, gatewayhttp.WriteForwardChatError)
}

// GrokDecision applies Grok health and returns failover, generic-output and
// same-provider retry decisions for the runner. It combines the health result
// with provider error settings and Grok payload classification; the runner
// separately checks its response-output window.
func (p *openAIRawChatAdapter) GrokDecision(ctx context.Context, resp *http.Response, b []byte, m string) *failover.UpstreamFailoverError {
	d := health.ApplyGrokExecutionHealth(ctx, p.s.Grok.Health, p.provider, resp.StatusCode, resp.Header, b, "", m)
	return health.GrokFailure(p.provider, resp.StatusCode, resp.Header, b, d)
}

// ObserveGrokError records the selected provider's native Chat rejection in
// request Ops state.
func (p *openAIRawChatAdapter) ObserveGrokError(r *http.Response, body []byte, msg, kind string) {
	gatewayhttp.AppendOpsUpstreamError(p.c, ops.OpsUpstreamErrorEvent{
		RuleBody: body, Platform: p.provider.Record.Platform, ProviderID: p.provider.Record.ID, ProviderName: p.provider.Record.Name, UpstreamStatusCode: r.StatusCode, UpstreamRequestID: requeststate.FirstNonEmpty(r.Header.Get("x-request-id"), r.Header.Get("xai-request-id")), Kind: kind, Message: msg,
	})
}

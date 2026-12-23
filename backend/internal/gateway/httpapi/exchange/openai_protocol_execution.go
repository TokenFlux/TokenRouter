package exchange

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	gatewaycredentials "github.com/TokenFlux/TokenRouter/internal/gateway/provider/credentials"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// openai_protocol_execution.go binds the compatible text entry to an
// attempt-local adapter. RunCompatibleText applies source policy before the
// selected Chat, Messages, Responses or Grok exchange. Caller observations
// retain the upstream model even when a partial result accompanies an error.

// OpenAITextExecutor binds app-owned protocol execution and shared session
// services. Each entry creates request-local adapter state while these service
// references remain available throughout synchronous forwarding and response
// observation.
type OpenAITextExecutor struct {
	Compact  *CompactExecutor      // shared Compact recovery executor
	Requests *OpenAIRequests       // shared upstream request builder
	Output   *OpenAIResponseOutput // shared response output bindings
	Grok     *GrokExecutor         // shared Grok execution adapter
	// text execution credential resolver
	Credentials *gatewaycredentials.Resolver
	// current fast-tier policy reader
	FastPolicy *modelinput.ExecutionFastPolicy
	// Continuation and PromptCache retain session state across attempts with
	// independent expiry rules. Continuation stores opaque Codex turn state per
	// provider/key/prompt key; PromptCache publishes the new prefix before
	// separately deleting its prior chain, so complete same-namespace updates
	// need caller coordination.
	// provider/key/prompt opaque turn-state storage
	Continuation *session.CompatResponses
	// Anthropic digest-prefix cache
	PromptCache *session.AnthropicPromptCache
	// Codex quota-header observation service
	CodexUsage *provideradapter.CodexUsageObserver
	// ForcedTemplate supplies optional Codex instructions for Messages conversion;
	// RunCompatibleText skips template rendering when this configured text is empty.
	ForcedTemplate string
	// ResponseTTL supplies PromptCache.Bind expiry. Configure this callback before
	// Messages execution can publish a new digest-chain cache binding.
	ResponseTTL func() time.Duration
}

// Chat executes Chat Completions using the selected attempt provider and
// protocol policy. It starts with an unisolated compatibility key; callers
// retain the HTTP context until conversion, reading and model capture finish,
// then inspect both result and error.
func (s *OpenAITextExecutor) Chat(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	return s.ChatWithCacheIsolation(ctx, c, provider, body, promptCacheKey, defaultMappedModel, false, tlsRouterMatch...)
}

// ChatWithCacheIsolation executes Chat using a new adapter for this call.
// compatPromptCacheTenantIsolated records whether the supplied key already
// carries API-key isolation, preventing RunCompatibleText from isolating
// that seed again; returned partial observations can accompany an error.
func (s *OpenAITextExecutor) ChatWithCacheIsolation(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, body []byte, promptCacheKey, defaultMappedModel string, compatPromptCacheTenantIsolated bool, tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult) (*gatewayexecution.Observation, error) {
	p := s.newConvertedResponsesAdapter(c, provider, protocol.ProtocolOpenAIChatCompletions, tlsRouterMatch)
	result, err := compat.RunCompatibleText(ctx, compat.TextInput{Source: protocol.ProtocolOpenAIChatCompletions, Body: body, CacheKey: promptCacheKey, MappedModel: defaultMappedModel, CacheIsolated: compatPromptCacheTenantIsolated}, p)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// chatError reads and handles an upstream HTTP rejection using Chat error
// writers. The caller retains response closure and can supply the canonical
// scheduling model; CompatError may return a failover signal instead of
// writing a final error.
func (s *OpenAITextExecutor) chatError(
	resp *http.Response,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	requestedModel ...string,
) (*gatewayexecution.Observation, error) {
	return s.Output.CompatError(resp, c, provider, gatewayhttp.WriteForwardChatError, gatewayhttp.WriteForwardChatErrorBody, requestedModel...)
}

// Messages executes one selected provider attempt through RunCompatibleText
// for Anthropic Messages input. The HTTP context and bound services remain live
// through synchronous output and model capture; callers inspect both returned
// observation and error before deciding completion or another provider.
func (s *OpenAITextExecutor) Messages(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, body []byte, promptCacheKey, defaultMappedModel string, tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult) (*gatewayexecution.Observation, error) {
	ports := s.newConvertedResponsesAdapter(c, provider, protocol.ProtocolAnthropicMessages, tlsRouterMatch)
	result, err := compat.RunCompatibleText(ctx, compat.TextInput{Source: protocol.ProtocolAnthropicMessages, Body: body, CacheKey: promptCacheKey, MappedModel: defaultMappedModel}, ports)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// messagesError handles an upstream HTTP rejection using Anthropic envelope
// and body writers. The caller owns response closure and may supply a
// scheduling model; CompatError can return a failover signal before final
// client error output.
func (s *OpenAITextExecutor) messagesError(
	resp *http.Response,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	requestedModel ...string,
) (*gatewayexecution.Observation, error) {
	return s.Output.CompatError(resp, c, provider, gatewayhttp.WriteForwardAnthropicError, gatewayhttp.WriteForwardAnthropicErrorBody, requestedModel...)
}

// GenerateContent executes one selected provider attempt through
// RunCompatibleText for Gemini GenerateContent input using out-of-band
// requeststate model and stream metadata. Callers keep c live until synchronous
// output and model capture finish and inspect both result and error.
func (s *OpenAITextExecutor) GenerateContent(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	promptCacheKey, defaultMappedModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	ports := s.newConvertedResponsesAdapter(c, provider, protocol.ProtocolGeminiGenerateContent, tlsRouterMatch)
	result, err := compat.RunCompatibleText(ctx, compat.TextInput{Source: protocol.ProtocolGeminiGenerateContent, Body: body, CacheKey: promptCacheKey, MappedModel: defaultMappedModel}, ports)
	out := result.DetachUsage()
	gatewayhttp.CaptureResponseModel(c, out)
	return out, err
}

// googleError handles an upstream HTTP rejection using Google Gemini envelope
// and body writers. The caller owns response closure and may supply a
// scheduling model; CompatError can return a failover signal before final
// client error output.
func (s *OpenAITextExecutor) googleError(
	resp *http.Response,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	requestedModel ...string,
) (*gatewayexecution.Observation, error) {
	return s.Output.CompatError(resp, c, provider, gatewayhttp.WriteForwardGoogleError, gatewayhttp.WriteForwardGoogleErrorBody, requestedModel...)
}

package compat

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// text_ingress.go applies source restrictions before handing an admitted
// request to one target. Legacy callers without a route can supply endpoint
// preferences. A resolved attempt keeps its protocol through local repairs.

// ErrCodexCLIOnly identifies a local codex_cli_only client restriction refusal.
// It is marked as a non-provider fault so rejecting unofficial clients never
// penalizes the selected provider's EWMA health score.
var ErrCodexCLIOnly = &CodexCLIOnlyError{}

// CodexCLIOnlyError reports that a provider only allows Codex official clients.
type CodexCLIOnlyError struct{}

// ChatProfile combines selected provider capabilities with resolved Chat dispatch observations.
type ChatProfile struct {
	gatewayprovider.MessagesProfile // selected provider capability snapshot
	// resolved upstream protocol identifier
	Protocol protocol.ProtocolID
	// Adaptive selects request-shape dispatch; NativeResponsesSupported permits
	// Responses-shaped input without Chat conversion. ProtocolSlotDefaults keeps
	// endpoint selection with configured slots instead of the generic Chat default.
	// OpenAIAPIKey identifies the OpenAI credential path used for cache isolation.
	Adaptive, NativeResponsesSupported, ProtocolSlotDefaults, OpenAIAPIKey bool
}

// TextInput contains only request-local data needed to rebuild an exchange.
// A credential retry keeps the cache namespace. A signature repair replaces
// the body and carries the original loss counters into the new exchange.
type TextInput struct {
	Source                protocol.ProtocolID
	Body                  []byte
	CacheKey, MappedModel string
	CacheIsolated         bool
	Losses                protocolanthropic.SignatureRetryLosses
}

// ResponsesInput contains preflight evidence for a Responses target.
// A stream hint may originate from the Gemini URL rather than the body.
type ResponsesInput struct {
	TextInput
	Profile        ChatProfile
	Model          string
	Stream         bool
	StreamHint     *bool
	ResponsesShape bool
}

// TextIngress binds the three upstream destinations to the current attempt.
// The selected adapter owns all client output and credential recovery.
type TextIngress interface {
	// PrepareMessages resolves the selected provider attempt, resets request
	// observations, and returns its Messages capability profile and dispatch
	// target. Identity or route errors stop execution before parsing client bytes.
	PrepareMessages(context.Context) (gatewayprovider.MessagesProfile, error)
	// DispatchMessages delegates non-Responses Messages routes using the raw
	// client body and fallback model. Returned results and
	// errors pass directly back to the outer caller.
	DispatchMessages(context.Context, protocol.ProtocolID, []byte, string) (*execution.Observation, error)
	// PrepareChat resolves the selected provider attempt, resets request
	// observations, and returns its Chat capability and protocol profile.
	// Identity preparation errors abort the attempt before body inspection.
	PrepareChat(context.Context) (ChatProfile, error)
	// DispatchChat delegates non-Responses Chat routes using the prepared
	// request bytes, prompt-cache seed, and fallback model. Returned results and
	// errors pass directly back to the outer caller.
	DispatchChat(context.Context, protocol.ProtocolID, []byte, string, string) (*execution.Observation, error)
	// DefaultChat reports whether dynamic Chat attempt policy selects raw Chat execution.
	DefaultChat() bool
	// ClientAllowed evaluates Codex official-client restrictions on Chat ingress requests.
	ClientAllowed(ctx context.Context, body []byte) bool
	// PolicyDenied records local business-policy denial telemetry in request Ops.
	PolicyDenied()
	// ConvertCursorResponsesToChat resolves target Chat model rules and converts an
	// input-shaped Cursor Chat request into Chat Completions JSON bytes via Exchange.
	// Syntax or capability errors return before delegating to the target route.
	ConvertCursorResponsesToChat(body []byte) ([]byte, error)

	Reject(int, string, string)
	SourceError(protocol.ProtocolID, int, string, string)
	SendResponses(context.Context, ResponsesInput) (*execution.Observation, error)
}

// Error returns the stable local-policy rejection message.
func (*CodexCLIOnlyError) Error() string {
	return "codex_cli_only restriction: only codex official clients are allowed"
}

// IsNonProviderFault reports true because client restriction is a local policy
// decision rather than an upstream provider fault.
func (*CodexCLIOnlyError) IsNonProviderFault() bool { return true }

// RunCompatibleText resolves source-specific shape and permissions once.
// Only a Responses destination receives the Responses-specific exchange.
// @project-doc docs/architecture/gateway_request_lifecycle.md#protocol_conversion_boundary
func RunCompatibleText(ctx context.Context, in TextInput, p TextIngress) (*execution.Observation, error) {
	switch in.Source {
	case protocol.ProtocolAnthropicMessages:
		profile, err := p.PrepareMessages(ctx)
		if err != nil {
			return nil, err
		}
		if route := profile.Upstream; route != "" && route != protocol.ProtocolOpenAIResponses {
			return p.DispatchMessages(ctx, route, in.Body, in.MappedModel)
		}

		return p.SendResponses(ctx, ResponsesInput{TextInput: in, Profile: ChatProfile{MessagesProfile: profile}})
	case protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent:
		return prepareChatIngress(ctx, in, p)
	default:
		return nil, fmt.Errorf("unsupported converted responses source protocol %q", in.Source)
	}
}

func prepareChatIngress(ctx context.Context, in TextInput, p TextIngress) (*execution.Observation, error) {
	source, body := in.Source, in.Body
	profile, err := p.PrepareChat(ctx)
	if err != nil {
		return nil, err
	}
	if !p.ClientAllowed(ctx, body) {
		p.PolicyDenied()
		if source == protocol.ProtocolGeminiGenerateContent {
			p.SourceError(source, http.StatusForbidden, "forbidden_error", "This provider only allows Codex official clients")
		} else {
			p.Reject(http.StatusForbidden, "forbidden_error", "This provider only allows Codex official clients")
		}
		return nil, ErrCodexCLIOnly
	}

	clientInfo, ok := requeststate.InspectConvertedClientBody(body)
	if !ok {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		parseErr := fmt.Errorf("parse %s request: invalid JSON object", source)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(parseErr)
	}
	originalModel := clientInfo.Model
	if source == protocol.ProtocolGeminiGenerateContent {
		if ctxModel := requeststate.ClientModelFromContext(ctx); ctxModel != "" {
			originalModel = ctxModel
		}
	} else if strings.TrimSpace(originalModel) == "" {
		originalModel = requeststate.ClientModelFromContext(ctx)
	}
	clientStream := clientInfo.Stream
	var clientStreamPtr *bool
	if source == protocol.ProtocolGeminiGenerateContent || !clientInfo.HasStream {
		if hinted, hasHint := requeststate.ClientStreamFromContext(ctx); hasHint {
			clientStream = hinted
			clientStreamPtr = &clientStream
		}
	}
	isResponsesShape := source == protocol.ProtocolOpenAIChatCompletions && !clientInfo.HasMessages && clientInfo.HasInput

	// Cursor input goes straight to a Messages exchange to preserve replay
	// signatures. Only a fixed Chat destination needs the Chat representation
	// before effort validation. Adaptive selection uses the original shape.
	if profile.Protocol != "" &&
		profile.Protocol != protocol.ProtocolOpenAIResponses &&
		profile.Protocol != protocol.ProtocolAnthropicMessages &&
		profile.Upstream != protocol.ProtocolAnthropicMessages &&
		isResponsesShape {
		convertedChatBody, convErr := p.ConvertCursorResponsesToChat(body)
		if convErr != nil {
			p.SourceError(source, http.StatusBadRequest, "invalid_request_error", convErr.Error())
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", convErr.Error()).WithCause(convErr)
		}
		body = convertedChatBody
		isResponsesShape = false
	}

	if profile.Platform == "grok" {
		if profile.Protocol == protocol.ProtocolOpenAIChatCompletions {
			return p.DispatchChat(ctx, protocol.ProtocolOpenAIChatCompletions, body, in.CacheKey, in.MappedModel)
		}
		if profile.Protocol == protocol.ProtocolOpenAIResponses || source == protocol.ProtocolGeminiGenerateContent {
			// Explicit Grok Responses routes and converted Gemini payloads execute
			// directly through GrokExecutor.ConvertedResponses (IR).
			return p.DispatchChat(ctx, protocol.ProtocolOpenAIResponses, body, in.CacheKey, in.MappedModel)
		}
		if profile.GrokOAuth {
			eligible, reason := grok.GrokBodyCodec().GrokChatResponsesBridgeEligibility(body)
			if eligible {
				return p.DispatchChat(ctx, protocol.ProtocolOpenAIResponses, body, in.CacheKey, in.MappedModel)
			}
			logging.L().Debug("grok chat_completions (ir): using raw fallback",
				zap.Int64("provider_id", profile.ID),
				zap.String("reason", reason),
			)
		}
		if isResponsesShape {
			convertedChatBody, convErr := p.ConvertCursorResponsesToChat(body)
			if convErr != nil {
				p.SourceError(source, http.StatusBadRequest, "invalid_request_error", convErr.Error())
				return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", convErr.Error()).WithCause(convErr)
			}
			body = convertedChatBody
		}
		return p.DispatchChat(ctx, protocol.ProtocolOpenAIChatCompletions, body, in.CacheKey, in.MappedModel)
	}

	if err := requeststate.ValidateOpenAIReasoningEffort(body, originalModel); err != nil {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}

	if profile.Adaptive && (!isResponsesShape || !profile.NativeResponsesSupported) {
		return dispatchRawChat(ctx, in, body, isResponsesShape, p)
	}
	if profile.Upstream == protocol.ProtocolAnthropicMessages {
		return p.DispatchChat(ctx, protocol.ProtocolAnthropicMessages, body, in.CacheKey, in.MappedModel)
	}
	if profile.Upstream == protocol.ProtocolOpenAIChatCompletions || (profile.Upstream == "" && !profile.ProtocolSlotDefaults && p.DefaultChat()) {
		return dispatchRawChat(ctx, in, body, isResponsesShape, p)
	}

	if strings.TrimSpace(originalModel) == "" {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "model is required")
	}

	in.Body = body
	return p.SendResponses(ctx, ResponsesInput{TextInput: in, Profile: profile, Model: originalModel, Stream: clientStream, StreamHint: clientStreamPtr, ResponsesShape: isResponsesShape})
}

func dispatchRawChat(ctx context.Context, in TextInput, body []byte, cursor bool, p TextIngress) (*execution.Observation, error) {
	if cursor {
		converted, err := p.ConvertCursorResponsesToChat(body)
		if err != nil {
			p.SourceError(in.Source, http.StatusBadRequest, "invalid_request_error", err.Error())
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("convert responses-shaped chat completions request: %w", err))
		}
		body = converted
	}
	return p.DispatchChat(ctx, protocol.ProtocolOpenAIChatCompletions, body, in.CacheKey, in.MappedModel)
}

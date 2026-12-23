package modelinput

import (
	"context"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// request_capabilities.go validates native Chat and Responses features
// against the resolved target for selection and dispatch.

const (
	// NativeChatFunctionToolsUnsupported identifies local candidate exhaustion
	// caused by the first-party Chat endpoint's function-tool restriction.
	NativeChatFunctionToolsUnsupported = "OPENAI_CHAT_FUNCTION_TOOLS_UNSUPPORTED"
)

// CheckNativeChatFunctionTools consumes the final route's effort-dependent
// tool capability. A rejection never triggers implicit protocol conversion.
func CheckNativeChatFunctionTools(ctx context.Context, target *gatewayprovider.ExecutionProvider, model string) error {
	if !requeststate.ChatFunctionToolsRequired(ctx) || target == nil || !target.View().IsOpenAI() ||
		target.Route.Protocol() != protocolcore.ProtocolOpenAIChatCompletions {
		return nil
	}
	resolved, err := gatewayprovider.ResolveModelAttributes(ctx, target, model, nil, string(protocolcore.ProtocolOpenAIChatCompletions))
	if err != nil {
		return err
	}
	state := modelrules.StateForEffort(requeststate.RoutingReasoningEffortFromContext(ctx))
	resolved = resolved.ForRequest(state)
	if resolved.Attributes.ToolCall != nil && !*resolved.Attributes.ToolCall {
		return apperror.BadRequest(NativeChatFunctionToolsUnsupported, "Function tools are not supported for this model on /v1/chat/completions. Use /v1/responses instead.")
	}
	return nil
}

// CheckResponsesFeatures rechecks a fixed or hydrated provider using the
// group model. Apply provider mapping exactly once for this check, matching
// the scheduler's candidate resolution before any outbound model rewrite.
func CheckResponsesFeatures(ctx context.Context, target *gatewayprovider.ExecutionProvider, model string) error {
	if !requeststate.ResponsesFeatures(ctx).Native() {
		return nil
	}
	mapped := gatewayprovider.ExecutionModelPolicy(target).UpstreamModel(ctx, model)
	resolved, err := gatewayprovider.ResolveModelAttributes(ctx, target, mapped, nil)
	if err != nil {
		return err
	}
	return CheckResolvedResponsesFeatures(ctx, target, resolved)
}

// CheckResolvedResponsesFeatures validates transport and final model together.
// The same admission rule applies to fixed WS turns, hydrated candidates
// and HTTP retries. An ordinary request adds no transport restrictions.
//
// Native Responses can cross a WebSocket to HTTP bridge while preserving
// the tool protocol. A Chat conversion loses video items and OAuth Lite
// rejects hosted tools even when passthrough is enabled. These are local
// capability failures, so callers retain healthy providers for other traffic.
func CheckResolvedResponsesFeatures(ctx context.Context, target *gatewayprovider.ExecutionProvider, resolved modelrules.Resolution) error {
	features := requeststate.ResponsesFeatures(ctx)
	if !features.Native() {
		return nil
	}
	route := target.Route.Protocol()
	// An unresolved route uses the provider's ordinary dispatch decision.
	// An explicit conversion must retain Responses at the upstream boundary.
	native := route == "" || route == protocolcore.ProtocolOpenAIResponses ||
		route == protocolcore.ProtocolResponsesWebSocket || route == protocolcore.ProtocolResponsesCompact
	if !native || gatewayprovider.ExecutionModelPolicy(target).RawChat() || !target.View().IsOpenAI() {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "This request requires a native OpenAI Responses route")
	}
	if features.Lite && target.View().IsOpenAIOAuth() && (features.HostedClock || features.Video) {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "OAuth Responses Lite cannot forward hosted clock or video_read tools")
	}

	// Evaluate each native Responses requirement through the resolved route
	// rules so catalog modalities, reference models, and administrator overrides
	// govern first-party OpenAI models and custom relays consistently.
	if features.Audio && !resolved.SupportsResponsesAudio() {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "The upstream model does not accept audio input")
	}
	if (features.Persistent || features.TimingHistory) && !resolved.SupportsResponsesPersistent() {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "The upstream model does not support persistent reasoning")
	}
	if features.HostedClock && !resolved.SupportsResponsesHostedClock() {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "The upstream model does not support the requested Responses tool")
	}
	if features.Video && !resolved.SupportsResponsesVideoRead() {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "The upstream model does not support the requested Responses tool")
	}
	return nil
}

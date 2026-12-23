package modelinput

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelidentity"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// thinking_request.go resolves model-family options for thinking-history
// filtering and effort conversion from resolved route attributes or model names.
// Thinking-history filtering depends on the effective model's replay format, so
// passback families and profile reference_model targets retain their historical
// blocks while Anthropic-oriented paths can clean invalid signatures. These
// wrappers resolve family flags for requeststate before filtering, retry
// cleanup, display-effort inference, or native effort conversion; omitted model
// and resolution arguments select the default Anthropic filters.

// FilterThinkingBlocksWithResolution delegates pre-forward cleanup using res
// when present so profile reference_model overrides govern relay aliases.
func FilterThinkingBlocksWithResolution(body []byte, res *modelrules.Resolution, mappedModel ...string) []byte {
	return requeststate.FilterThinkingBlocks(body, thinkingRequestOptionsForResolution(res, mappedModel...))
}

// FilterThinkingBlocksForRetryWithResolution delegates retry cleanup using res
// when present before falling back to mappedModel.
func FilterThinkingBlocksForRetryWithResolution(body []byte, res *modelrules.Resolution, mappedModel ...string) []byte {
	return requeststate.FilterThinkingBlocksForRetry(body, thinkingRequestOptionsForResolution(res, mappedModel...))
}

// FilterThinkingBlocksForRetryFromError delegates error-offset-aware retry
// cleanup under the mapped model's retry gate and returns removed nonempty
// signature digests. Passback-required and unknown families keep their supplied
// bytes and return nil digests.
func FilterThinkingBlocksForRetryFromError(body, errBody []byte, mappedModel ...string) ([]byte, [][32]byte) {
	return requeststate.FilterThinkingBlocksForRetryFromError(body, errBody, thinkingRequestOptions(mappedModel...))
}

// FilterThinkingBlocksForRetryFromErrorWithResolution delegates index-aware
// retry cleanup under the effective thinking policy of res and mappedModel.
func FilterThinkingBlocksForRetryFromErrorWithResolution(body, errBody []byte, res *modelrules.Resolution, mappedModel ...string) ([]byte, [][32]byte) {
	return requeststate.FilterThinkingBlocksForRetryFromError(body, errBody, thinkingRequestOptionsForResolution(res, mappedModel...))
}

// FilterSignatureSensitiveBlocksForRetryWithResolution delegates
// signature-sensitive retry cleanup using res when available.
func FilterSignatureSensitiveBlocksForRetryWithResolution(body []byte, res *modelrules.Resolution, mappedModel ...string) []byte {
	return requeststate.FilterSignatureSensitiveBlocksForRetry(body, thinkingRequestOptionsForResolution(res, mappedModel...))
}

// ApplyThinkingEnabledFallback retains a supplied effort pointer, including
// empty text, before examining body thinking state. With no pointer, enabled
// or adaptive thinking can select the mapped family's display default.
func ApplyThinkingEnabledFallback(effort *string, body []byte, mappedModel string) *string {
	return requeststate.ApplyThinkingEnabledFallback(effort, body, thinkingRequestOptions(mappedModel))
}

// ApplyThinkingEnabledFallbackWithResolution retains any supplied effort
// pointer or derives the enabled-thinking display default from res and mappedModel.
func ApplyThinkingEnabledFallbackWithResolution(effort *string, body []byte, res *modelrules.Resolution, mappedModel string) *string {
	return requeststate.ApplyThinkingEnabledFallback(effort, body, thinkingRequestOptionsForResolution(res, mappedModel))
}

// NormalizeChineseLLMThinkingWithResolution converts exact enabled
// thinking.type to adaptive for MiniMax M-family models and profile references
// resolving to passback adaptive thinking.
func NormalizeChineseLLMThinkingWithResolution(body []byte, res *modelrules.Resolution, mappedModel string) ([]byte, bool) {
	normalized := modelidentity.EffectiveThinkingModel(res, mappedModel)
	minimaxAdaptive := strings.HasPrefix(normalized, "minimax-m") ||
		(res != nil && res.Rules.SignatureMode == "passback" && res.Rules.ThinkingMode == "adaptive")
	return requeststate.NormalizeChineseLLMThinking(body, minimaxAdaptive)
}

// thinkingRequestOptions selects replay and family flags from the first
// optional mapped model. With no model it enables initial and retry filters;
// passback identity, native DeepSeek effort, GLM family, and exact GLM 5.3 are
// resolved independently.
func thinkingRequestOptions(models ...string) requeststate.ThinkingRequestOptions {
	return thinkingRequestOptionsForResolution(nil, models...)
}

// thinkingRequestOptionsForResolution derives replay and family flags from an
// optional resolved route and fallback model names. Omitted resolution and
// model arguments keep default strict Anthropic filters enabled.
func thinkingRequestOptionsForResolution(res *modelrules.Resolution, models ...string) requeststate.ThinkingRequestOptions {
	options := requeststate.ThinkingRequestOptions{PreFilter: true, RetryFilters: true, DummySignature: protocolcore.DummyThoughtSignature}
	if res == nil && len(models) == 0 {
		return options
	}
	protocol := modelidentity.ThinkingProtocolForResolution(res, models...)
	options.PreFilter = protocol == modelidentity.ThinkingProtocolAnthropicStrict
	options.RetryFilters = protocol == modelidentity.ThinkingProtocolAnthropicStrict
	options.PassbackRequired = protocol == modelidentity.ThinkingProtocolPassbackRequired
	normalized := modelidentity.EffectiveThinkingModel(res, models...)
	options.NativeReasoningEffort = strings.HasPrefix(normalized, "deepseek-")
	options.GLM = strings.HasPrefix(normalized, "glm-") || (res != nil && res.Rules.ThinkingMode == "glm53")
	options.GLM53 = normalized == "glm-5.3" || (res != nil && res.Rules.ThinkingMode == "glm53")
	return options
}

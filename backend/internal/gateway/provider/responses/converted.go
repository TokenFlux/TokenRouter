package responses

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// converted.go executes merged IR protocol conversion onto OpenAI-
// compatible Responses upstreams for Anthropic Messages, OpenAI Chat
// Completions, and Gemini GenerateContent clients.
// Cross-protocol Responses execution requires coordinated model mapping,
// lossless prompt-cache seeding, Codex OAuth adaptation, signature recovery,
// and deferred stream commitment without round-tripping client JSON through
// subset structs that discard unmodeled Extra fields.
//
// RunConvertedResponses parameterizes client-specific admission, full-history
// conversion, and Grok cache routing by source protocol while sharing one
// convert.Exchange request pipeline and the merged ReadConvertedStreaming and
// ReadConvertedBuffered response readers. Cursor Chat requests carrying top-
// level input without messages preserve native Responses payloads on Responses
// upstreams and convert through convert.NewExchange when routed elsewhere.

// CursorResponsesUnsupportedFields identifies extension fields removed from raw
// Responses-shaped Chat input before tier and OAuth compatibility preparation.
var CursorResponsesUnsupportedFields = []string{"prompt_cache_retention", "safety_identifier", "metadata", "stream_options"}

// convertedResponsesBodyPatch specifies lossless top-level JSON edits applied
// after convert.Exchange.UpstreamRequest or on raw Cursor Responses bodies.
type convertedResponsesBodyPatch struct {
	Model                string                                  // target upstream model when non-empty
	ForceStream          bool                                    // sets top-level stream=true when enabled
	DeleteFields         []string                                // top-level member names to remove
	OnDeleteField        func(key string, rawVal jsontext.Value) // optional observer invoked before removing an existing DeleteFields member
	SetServiceTier       string                                  // explicit service_tier value to set when non-empty
	NormalizeServiceTier bool                                    // canonicalizes existing service_tier via ServiceTierValue
	InjectPromptCacheKey string                                  // prompt_cache_key injected when absent or blank
	ReconcileEffort      func(converted string) string           // optional callback rewriting reasoning.effort
}

// RunConvertedResponses runs a prepared Responses exchange. Native Messages,
// raw Chat and Grok dispatch have already left the shared ingress.
func RunConvertedResponses(ctx context.Context, in compat.ResponsesInput, p ConvertedResponsesPorts) (*gatewayexecution.Observation, error) {
	switch in.Source {
	case protocol.ProtocolAnthropicMessages:
		return runConvertedMessagesToResponses(ctx, in, p)
	case protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent:
		return runConvertedChatToResponses(ctx, in, p)
	default:
		return nil, fmt.Errorf("unsupported converted responses source protocol %q", in.Source)
	}
}

// runConvertedMessagesToResponses retains full history and the caller cache
// seed. Recovery starts from client bytes instead of a partially encoded body.
func runConvertedMessagesToResponses(ctx context.Context, in compat.ResponsesInput, p ConvertedResponsesPorts) (*gatewayexecution.Observation, error) {
	profile := in.Profile.MessagesProfile
	body, promptCacheKey, defaultMappedModel := in.Body, in.CacheKey, in.MappedModel
	sourceLosses := in.Losses
	startTime := time.Now()

	clientInfo, ok := requeststate.InspectConvertedClientBody(body)
	if !ok {
		p.SourceError(protocol.ProtocolAnthropicMessages, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		parseErr := errors.New("parse anthropic request: invalid JSON object")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(parseErr)
	}
	if err := requeststate.ValidateOpenAIReasoningEffort(body, clientInfo.Model); err != nil {
		p.SourceError(protocol.ProtocolAnthropicMessages, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}

	originalModel := clientInfo.Model
	normalizedModel := clientInfo.Model
	clientStream := clientInfo.Stream
	plan := p.ConversionPlan(normalizedModel, defaultMappedModel)
	billingModel, upstreamModel := plan.BillingModel, plan.UpstreamModel

	promptCacheKey = strings.TrimSpace(promptCacheKey)
	apiKeyID := plan.APIKeyID
	anthropicDigestChain := ""
	anthropicMatchedDigestChain := ""
	compatPromptCacheInjected := false

	// Reuse Claude Code's session seed for Grok prompt caching when no explicit
	// prompt_cache_key was supplied by the caller.
	if promptCacheKey == "" && profile.Platform == "grok" {
		if sessionSeed := p.ClaudeSession(body); sessionSeed != "" {
			promptCacheKey = sessionSeed
			compatPromptCacheInjected = true
		} else if sessionSeed := session.AnthropicMetadataPromptCacheKeyBytes(body); sessionSeed != "" {
			promptCacheKey = sessionSeed
			compatPromptCacheInjected = true
		}
	}
	// Derive automatic compatibility cache keys from lossless raw-byte metadata,
	// ephemeral cache_control anchors, or digest-prefix chains before conversion.
	if promptCacheKey == "" && compat.ShouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		promptCacheKey = session.AnthropicMetadataPromptCacheKeyBytes(body)
		if promptCacheKey == "" {
			promptCacheKey = compat.DeriveAnthropicCacheControlPromptCacheKeyBytes(body)
		}
		if promptCacheKey == "" {
			anthropicDigestChain = session.BuildAnthropicDigestChainBytes(body)
			if reusedKey, matchedChain := p.FindDigestKey(apiKeyID, anthropicDigestChain); reusedKey != "" {
				promptCacheKey = reusedKey
				anthropicMatchedDigestChain = matchedChain
			} else {
				promptCacheKey = session.AnthropicDigestPromptCacheKey(anthropicDigestChain)
			}
		}
		compatPromptCacheInjected = promptCacheKey != ""
	}

	compatTodoGuardEnabled := compat.ShouldAutoInjectPromptCacheKeyForCompat(upstreamModel)
	compatTurnState := ""

	dialect, err := p.ResolveResponsesDialect(upstreamModel, body)
	if err != nil {
		return nil, fmt.Errorf("resolve responses dialect: %w", err)
	}
	exchange, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolAnthropicMessages,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect:  dialect,
		},
		ClientModel: originalModel,
		Runtime:     ir.DefaultRuntime(),
	})
	if err != nil {
		p.SourceError(protocol.ProtocolAnthropicMessages, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("convert anthropic to responses: %w", err))
	}
	responsesBody, err := exchange.UpstreamRequest()
	if err != nil {
		p.SourceError(protocol.ProtocolAnthropicMessages, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("encode converted responses request: %w", err))
	}
	// A recursive Grok recovery may already have stripped the client Messages
	// body. Those losses belong to this rebuilt request across retry attempts.
	if sourceLosses.Tokens > 0 || sourceLosses.Reasoning > 0 {
		exchange.SetSignatureRetryLosses(sourceLosses.Tokens, sourceLosses.Reasoning)
	}
	upstream.ObserveExchangeConversion(ctx, exchange)

	tierOverride := ""
	if plan.BetaFast {
		tierOverride = "priority"
	}
	var reconcileEffort func(string) string
	// Skip MessagesEffortValue reconciliation when thinking is explicitly disabled
	// so an accompanying output_config.effort cannot override the dialect fallback.
	if !clientInfo.ThinkingDisabled && !dialect.StripEffort {
		reconcileEffort = func(converted string) string {
			return p.MessagesEffortValue(clientInfo.ClientEffort, upstreamModel, converted)
		}
	}
	responsesBody, _, err = patchConvertedResponsesBody(responsesBody, convertedResponsesBodyPatch{
		Model:           upstreamModel,
		ForceStream:     true,
		SetServiceTier:  tierOverride,
		ReconcileEffort: reconcileEffort,
	})
	if err != nil {
		return nil, fmt.Errorf("patch converted responses request: %w", err)
	}

	if compatTodoGuardEnabled && !profile.UsesCodex {
		responsesBody, _ = compat.AppendOpenAICompatClaudeCodeTodoGuardBytes(responsesBody)
	}

	if profile.UsesCodex && profile.Platform != "grok" {
		var codexErr error
		responsesBody, upstreamModel, promptCacheKey, codexErr = applyConvertedCodexTransform(responsesBody, convertedCodexTransformInput{
			ConversionPlan:  plan,
			ForMessages:     true,
			OriginalModel:   originalModel,
			NormalizedModel: normalizedModel,
			PromptCacheKey:  promptCacheKey,
			ToolNameReverse: p.ToolNameReverse,
			RenderTemplate:  p.ForcedInstructions,
		})
		if codexErr != nil {
			if valErr, ok := errors.AsType[*convertedCodexValidationError](codexErr); ok {
				p.SourceError(protocol.ProtocolAnthropicMessages, http.StatusBadRequest, "invalid_request_error", valErr.Error())
				return nil, valErr.Unwrap()
			}
			return nil, codexErr
		}
		if compat.ShouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
			compatTurnState = p.TurnState(ctx, promptCacheKey)
		}
	}

	logFields := []zap.Field{
		zap.Int64("provider_id", profile.ID),
		zap.String("original_model", originalModel),
		zap.String("normalized_model", normalizedModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", true),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", upstream.HashSensitiveValueForLog(promptCacheKey)),
		)
	}
	if compatTurnState != "" {
		logFields = append(logFields, zap.Bool("compat_turn_state_attached", true))
	}
	logging.L().Debug("openai messages (ir): model mapping applied", logFields...)

	if profile.Type == "apikey" {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			responsesBody, _, err = patchConvertedResponsesBody(responsesBody, convertedResponsesBodyPatch{
				InjectPromptCacheKey: trimmedKey,
			})
			if err != nil {
				return nil, fmt.Errorf("inject prompt_cache_key: %w", err)
			}
		}
	}

	return convertedAttempt{
		input: in, plan: plan, exchange: exchange, body: responsesBody, started: startTime,
		original: originalModel, upstreamModel: upstreamModel, stream: clientStream, cacheKey: promptCacheKey,
		turnState: compatTurnState, digest: anthropicDigestChain, matchedDigest: anthropicMatchedDigestChain,
	}.run(ctx, p)
}

// runConvertedChatToResponses retains the source protocol for tool and event
// restoration even when Cursor supplied Responses-shaped input over Chat.
func runConvertedChatToResponses(ctx context.Context, in compat.ResponsesInput, p ConvertedResponsesPorts) (*gatewayexecution.Observation, error) {
	profile, source, body := in.Profile, in.Source, in.Body
	promptCacheKey, defaultMappedModel := in.CacheKey, in.MappedModel
	compatPromptCacheTenantIsolated := in.CacheIsolated
	originalModel, clientStream, clientStreamPtr, isResponsesShape := in.Model, in.Stream, in.StreamHint, in.ResponsesShape
	startTime := time.Now()
	plan := p.ConversionPlan(originalModel, defaultMappedModel)
	billingModel, upstreamModel := plan.BillingModel, plan.UpstreamModel

	promptCacheKey = strings.TrimSpace(promptCacheKey)
	compatPromptCacheInjected := false
	if source == protocol.ProtocolGeminiGenerateContent && len(promptCacheKey) > 64 {
		// Isolate and bound caller-supplied Gemini session keys above OpenAI's
		// 64-character prompt_cache_key limit before Codex or API Key injection.
		promptCacheKey = "gem_" + upstream.IsolateSessionID(plan.APIKeyID, promptCacheKey)
		if profile.OpenAIAPIKey {
			compatPromptCacheTenantIsolated = true
		}
	}
	if promptCacheKey == "" && (profile.UsesCodex || profile.OpenAIAPIKey) && compat.ShouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		switch {
		case source == protocol.ProtocolOpenAIChatCompletions && !isResponsesShape:
			promptCacheKey = compat.DeriveCompatPromptCacheKeyBytes(body, upstreamModel)
		case source == protocol.ProtocolGeminiGenerateContent:
			promptCacheKey = compat.DeriveGeminiCompatPromptCacheKeyBytes(body, upstreamModel)
		}
		compatPromptCacheInjected = promptCacheKey != ""
		if compatPromptCacheInjected && profile.OpenAIAPIKey {
			promptCacheKey = upstream.IsolateSessionID(plan.APIKeyID, promptCacheKey)
			compatPromptCacheTenantIsolated = true
		}
	}

	dialect, err := p.ResolveResponsesDialect(upstreamModel, body)
	if err != nil {
		return nil, fmt.Errorf("resolve responses dialect: %w", err)
	}
	exchange, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   source,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect:  dialect,
		},
		ClientModel:  originalModel,
		ClientStream: clientStreamPtr,
		Runtime:      ir.DefaultRuntime(),
	})
	if err != nil {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("convert %s to responses: %w", source, err))
	}

	var responsesBody []byte
	if isResponsesShape {
		// Cursor input-shaped requests targeting Responses upstream preserve raw
		// Responses fields, force stream=true for SSE response readers, strip
		// incompatible Cursor extensions, normalize service_tier via jsontext, and
		// collect deleted-field losses during the same single top-level parse.
		var cursorLosses []ir.Loss
		responsesBody, _, err = patchConvertedResponsesBody(body, convertedResponsesBodyPatch{
			Model:                upstreamModel,
			ForceStream:          true,
			DeleteFields:         CursorResponsesUnsupportedFields,
			NormalizeServiceTier: true,
			OnDeleteField: func(key string, rawVal jsontext.Value) {
				if loss, ok := cursorDeletedFieldLoss(key, rawVal); ok {
					cursorLosses = append(cursorLosses, loss)
				}
			},
		})
		if err != nil {
			p.SourceError(source, http.StatusBadRequest, "invalid_request_error", err.Error())
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("patch responses-shape chat body: %w", err))
		}
		// Replace Exchange's unused re-encoded request losses with losses from the
		// raw Cursor body actually sent upstream while preserving response losses.
		exchange.ReplaceRequestLosses(cursorLosses)
	} else {
		responsesBody, err = exchange.UpstreamRequest()
		if err != nil {
			p.SourceError(source, http.StatusBadRequest, "invalid_request_error", err.Error())
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("encode converted responses request: %w", err))
		}
		responsesBody, _, err = patchConvertedResponsesBody(responsesBody, convertedResponsesBodyPatch{
			Model:                upstreamModel,
			ForceStream:          true,
			NormalizeServiceTier: true,
		})
		if err != nil {
			return nil, fmt.Errorf("patch converted responses request: %w", err)
		}
	}
	upstream.ObserveExchangeConversion(ctx, exchange)

	logFields := []zap.Field{
		zap.Int64("provider_id", profile.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
		zap.Bool("responses_shape", isResponsesShape),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", upstream.HashSensitiveValueForLog(promptCacheKey)),
		)
	}
	debugLabel := "openai chat_completions (ir): model mapping applied"
	if source == protocol.ProtocolGeminiGenerateContent {
		debugLabel = "openai gemini_generate_content (ir): model mapping applied"
	}
	logging.L().Debug(debugLabel, logFields...)

	if profile.UsesCodex {
		isJSONObject := strings.EqualFold(strings.TrimSpace(extractResponsesBodyTextFormatType(responsesBody)), "json_object")
		var codexErr error
		responsesBody, upstreamModel, promptCacheKey, codexErr = applyConvertedCodexTransform(responsesBody, convertedCodexTransformInput{
			ConversionPlan:   plan,
			ForMessages:      false,
			IsResponsesShape: isResponsesShape,
			IsJSONObject:     isJSONObject,
			OriginalModel:    originalModel,
			PromptCacheKey:   promptCacheKey,
			ToolNameReverse:  p.ToolNameReverse,
		})
		if codexErr != nil {
			if valErr, ok := errors.AsType[*convertedCodexValidationError](codexErr); ok {
				if source == protocol.ProtocolGeminiGenerateContent {
					p.SourceError(source, http.StatusBadRequest, "invalid_request_error", valErr.Error())
				} else {
					p.Reject(http.StatusBadRequest, "invalid_request_error", valErr.Error())
				}
				return nil, valErr.Unwrap()
			}
			return nil, codexErr
		}
	}
	if profile.Type == "apikey" {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			responsesBody, _, err = patchConvertedResponsesBody(responsesBody, convertedResponsesBodyPatch{
				InjectPromptCacheKey: trimmedKey,
			})
			if err != nil {
				return nil, fmt.Errorf("inject prompt_cache_key: %w", err)
			}
		}
	}

	// The isolated key belongs to this request. A credential repair must
	// not scope it a second time when re-entering source preparation.
	in.CacheKey, in.CacheIsolated = promptCacheKey, compatPromptCacheTenantIsolated
	return convertedAttempt{
		input: in, plan: plan, exchange: exchange, body: responsesBody, started: startTime,
		original: originalModel, upstreamModel: upstreamModel, stream: clientStream, cacheKey: promptCacheKey,
		stripEffort: dialect.StripEffort,
	}.run(ctx, p)
}

// cursorDeletedFieldLoss classifies one stripped Cursor extension member into
// an extra_dropped ir.Loss record. Consumed stream_options.include_usage
// toggles and null stream_options values return false because Exchange applies
// include_usage during response encoding without losing request semantics.
func cursorDeletedFieldLoss(key string, rawVal jsontext.Value) (ir.Loss, bool) {
	if key == "stream_options" && !cursorStreamOptionsHasDroppedKeys(rawVal) {
		return ir.Loss{}, false
	}
	return ir.Loss{
		Kind:   ir.LossExtraDropped,
		Path:   key,
		Detail: key,
	}, true
}

// cursorStreamOptionsHasDroppedKeys reports whether rawVal carries any
// stream_options content other than null or the consumed include_usage toggle
// without copying nested values.
func cursorStreamOptionsHasDroppedKeys(rawVal jsontext.Value) bool {
	trimmed := bytes.TrimSpace(rawVal)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	if trimmed[0] != '{' {
		return true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return true
	}
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil || kTok.Kind() != '"' {
			return true
		}
		if kTok.String() != "include_usage" {
			return true
		}
		if err := dec.SkipValue(); err != nil {
			return true
		}
	}
	return false
}

// patchConvertedResponsesBody applies model, stream, service_tier, effort, and
// prompt_cache_key edits onto ordered raw JSON object members without decoding
// unmodeled fields or rounding large integers. When patch.OnDeleteField is set,
// it observes each matched DeleteFields member before removal during the same
// parse. It returns the updated JSON bytes alongside any resolved canonical
// service_tier string, or an error when body is not a valid JSON object.
func patchConvertedResponsesBody(body []byte, patch convertedResponsesBodyPatch) ([]byte, string, error) {
	members, err := requeststate.ReadConvertedObjectMembers(body)
	if err != nil {
		return nil, "", err
	}

	for _, delKey := range patch.DeleteFields {
		rawVal, ok := requeststate.FindConvertedMember(members, delKey)
		if !ok {
			continue
		}
		if patch.OnDeleteField != nil {
			patch.OnDeleteField(delKey, rawVal)
		}
		members = requeststate.DeleteConvertedMember(members, delKey)
	}

	if patch.Model != "" {
		rawModel, err := jsonv2.Marshal(patch.Model, jsontext.AllowInvalidUTF8(true))
		if err != nil {
			return nil, "", err
		}
		members = requeststate.UpsertConvertedMember(members, "model", rawModel)
	}
	if patch.ForceStream {
		members = requeststate.UpsertConvertedMember(members, "stream", jsontext.Value("true"))
	}

	resolvedTier := ""
	if patch.SetServiceTier != "" {
		rawTier, err := jsonv2.Marshal(patch.SetServiceTier, jsontext.AllowInvalidUTF8(true))
		if err != nil {
			return nil, "", err
		}
		members = requeststate.UpsertConvertedMember(members, "service_tier", rawTier)
		resolvedTier = patch.SetServiceTier
	} else if patch.NormalizeServiceTier {
		if rawExisting, ok := requeststate.FindConvertedMember(members, "service_tier"); ok {
			var tierStr string
			if jsonv2.Unmarshal(rawExisting, &tierStr, jsontext.AllowInvalidUTF8(true)) == nil && tierStr != "" {
				norm := protocolopenai.ServiceTierValue(tierStr)
				if norm == "" {
					members = requeststate.DeleteConvertedMember(members, "service_tier")
				} else {
					resolvedTier = norm
					if norm != tierStr {
						rawNorm, err := jsonv2.Marshal(norm, jsontext.AllowInvalidUTF8(true))
						if err != nil {
							return nil, "", err
						}
						members = requeststate.UpsertConvertedMember(members, "service_tier", rawNorm)
					}
				}
			}
		}
	}

	if patch.ReconcileEffort != nil {
		if rawReasoning, ok := requeststate.FindConvertedMember(members, "reasoning"); ok {
			if subMembers, subErr := requeststate.ReadConvertedObjectMembers(rawReasoning); subErr == nil {
				if rawEff, hasEff := requeststate.FindConvertedMember(subMembers, "effort"); hasEff {
					var curEffort string
					if jsonv2.Unmarshal(rawEff, &curEffort, jsontext.AllowInvalidUTF8(true)) == nil {
						nextEffort := patch.ReconcileEffort(curEffort)
						if nextEffort != curEffort {
							if nextEffort == "" {
								subMembers = requeststate.DeleteConvertedMember(subMembers, "effort")
							} else {
								rawNext, err := jsonv2.Marshal(nextEffort, jsontext.AllowInvalidUTF8(true))
								if err != nil {
									return nil, "", err
								}
								subMembers = requeststate.UpsertConvertedMember(subMembers, "effort", rawNext)
							}
							rebuiltReasoning, err := requeststate.EncodeConvertedObjectMembers(subMembers)
							if err != nil {
								return nil, "", err
							}
							members = requeststate.UpsertConvertedMember(members, "reasoning", rebuiltReasoning)
						}
					}
				}
			}
		}
	}

	if patch.InjectPromptCacheKey != "" {
		existingKey := ""
		if rawExisting, ok := requeststate.FindConvertedMember(members, "prompt_cache_key"); ok {
			_ = jsonv2.Unmarshal(rawExisting, &existingKey, jsontext.AllowInvalidUTF8(true))
		}
		if strings.TrimSpace(existingKey) == "" {
			rawKey, err := jsonv2.Marshal(patch.InjectPromptCacheKey, jsontext.AllowInvalidUTF8(true))
			if err != nil {
				return nil, "", err
			}
			members = requeststate.UpsertConvertedMember(members, "prompt_cache_key", rawKey)
		}
	}

	encoded, err := requeststate.EncodeConvertedObjectMembers(members)
	if err != nil {
		return nil, "", err
	}
	return encoded, resolvedTier, nil
}

// extractResponsesBodyTextFormatType reads text.format.type from raw Responses
// JSON bytes using jsontext without decoding unrelated request fields. Missing,
// non-object, malformed, or non-string format members return an empty string.
func extractResponsesBodyTextFormatType(body []byte) string {
	members, err := requeststate.ReadConvertedObjectMembers(body)
	if err != nil {
		return ""
	}
	rawText, ok := requeststate.FindConvertedMember(members, "text")
	if !ok {
		return ""
	}
	textMembers, err := requeststate.ReadConvertedObjectMembers(rawText)
	if err != nil {
		return ""
	}
	rawFmt, ok := requeststate.FindConvertedMember(textMembers, "format")
	if !ok {
		return ""
	}
	return requeststate.ExtractSubObjectStringMember(rawFmt, "type")
}

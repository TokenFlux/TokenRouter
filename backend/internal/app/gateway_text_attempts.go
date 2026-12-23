package app

import (
	"context"

	"github.com/gin-gonic/gin"

	conversationhttp "github.com/TokenFlux/TokenRouter/internal/gateway/conversation/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// gateway_text_attempts.go composes one HTTP generation runtime for all client protocols.

// provideTextAttemptBindings adds continuation, session and group recovery
// to the same service instances used by media and WebSocket connections.
func provideTextAttemptBindings(
	common transportBindings,
	choices *selection.Compatible,
	generic *selection.Generic,
	unified *gatewayexchange.UnifiedTextExecutor,
	availability *gatewayModelAvailability,
	cooldown *provider.RetryCooldown,
	auxiliary *gatewayexchange.OpenAIAuxiliary,
) conversationhttp.AttemptBindings {
	b := conversationhttp.AttemptBindings{
		Support: common.Support, Recorder: common.Recorder, Diagnoser: common.Diagnoser,
		Forward: conversationhttp.ForwardPorts{
			Policy:             common.Policy,
			ReplaceModelInBody: openaiwire.ReplaceModelInBody,
		},
		Selection: conversationhttp.SelectionPorts{
			UpdateCodexUsageSnapshotFromHeaders: common.UpdateCodexUsage,
		},
	}
	if common.Choices != nil {
		b.Selection.ReportSelection = common.Choices.ReportOpenAIProviderScheduleResultForSelection
		b.Selection.RecordOpenAIProviderSwitchForSelection = common.Choices.RecordOpenAIProviderSwitchForSelection
	}
	if availability != nil {
		b.ResolvedDiagnoser = availability.Resolved
	}
	if choices != nil {
		b.Selection.SelectText = choices.SelectText
		b.Sessions.StickyProviderID = choices.StickyProviderID
		b.Selection.ObserveOpenAIProviderHealthFailure = choices.ObserveOpenAIProviderHealthFailure
	}
	if generic != nil {
		b.Sessions.New = generic.NewSessionAttempts
		b.Sessions.Track = generic.TrackSessionAttempt
		b.Sessions.IncrementRPM = generic.IncrementProviderRPM
	}
	if unified != nil {
		if unified.Antigravity != nil {
			b.Forward.ForwardAntigravityGemini = unified.Antigravity.ForwardGemini
		}
		if unified.Gemini != nil {
			b.Forward.ForwardGeminiNative = unified.Gemini.ForwardNative
			if unified.Gemini.Runtime != nil {
				b.Forward.GeminiAttributes = unified.Gemini.Runtime.Attributes
			}
		}

		b.Forward.Exchange = unified.Exchange
	}
	if cooldown != nil {
		b.Selection.TempUnschedule = messageRetryCooldown(cooldown)
	}
	if unified != nil {
		b.Forward.ForwardGeminiCountTokens = func(ctx context.Context, c *gin.Context, target *gatewaycapture.ExecutionProvider, body []byte, requested, mapped string) error {
			return gatewayexchange.ForwardConvertedGeminiCountTokens(ctx, c, target, body, requested, mapped, unified.Anthropic, auxiliary)
		}
	}

	return b
}

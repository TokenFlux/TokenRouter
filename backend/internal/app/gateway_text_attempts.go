package app

import (
	"context"

	"github.com/gin-gonic/gin"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/textattempt"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// gateway_text_attempts.go composes one HTTP generation runtime for all client protocols.

// provideTextAttemptBindings adds continuation, session and group recovery
// to the same service instances used by media and WebSocket connections.
func provideTextAttemptBindings(
	common attemptsupport.Bindings,
	records GatewayCompletionRecorders,
	choices *selection.Compatible,
	generic *selection.Generic,
	unified *gatewayhttp.UnifiedTextExecutor,
	availability *gatewayModelAvailability,
) textattempt.Bindings {
	b := textattempt.Bindings{
		Support: common.Support, Recorder: common.Recorder, NativeRecorder: records.Forward, Diagnoser: common.Diagnoser,
		Forward: textattempt.ForwardPorts{
			MatchOpenAITLSFingerprintRouterForRequest: common.Forward.MatchOpenAITLSFingerprintRouterForRequest,
			EnforceOpenAIClientPolicyForRequest:       common.Forward.EnforceOpenAIClientPolicyForRequest,
			ReplaceModelInBody:                        openaiwire.ReplaceModelInBody,
		},
		Selection: textattempt.SelectionPorts{
			ReportSelection:                        common.Selection.ReportSelection,
			RecordOpenAIProviderSwitchForSelection: common.Selection.RecordOpenAIProviderSwitchForSelection,
			UpdateCodexUsageSnapshotFromHeaders:    common.Selection.UpdateCodexUsageSnapshotFromHeaders,
		},
	}
	if availability != nil {
		b.ResolvedDiagnoser = availability.Resolved
	}
	if choices != nil {
		b.Selection.SelectText = choices.SelectText
		b.Sessions.StickyProviderID = choices.StickyProviderID
		b.Selection.ObserveOpenAIProviderHealthFailure = common.Selection.ObserveOpenAIProviderHealthFailure
	}
	if generic != nil {
		b.Selection.SingleProviderGroup = generic.IsSingleAntigravityProviderGroup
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
	return b
}

// provideTextAttemptRuntime creates text attempt state from the assembled
// bindings.
func provideTextAttemptRuntime(b textattempt.Bindings, digest *session.DigestSessionStore, cooldown *provider.RetryCooldown, unified *gatewayhttp.UnifiedTextExecutor, auxiliary *gatewayhttp.OpenAIAuxiliary) *textattempt.Runtime {
	if digest != nil {
		b.Forward.SaveGeminiSession = messageDigestSave(digest)
	}
	if cooldown != nil {
		b.Selection.TempUnschedule = messageRetryCooldown(cooldown)
	}
	if unified != nil {
		b.Forward.ForwardGeminiCountTokens = func(ctx context.Context, c *gin.Context, target *gatewaycapture.ExecutionProvider, body []byte, requested, mapped string) error {
			return gatewayhttp.ForwardConvertedGeminiCountTokens(ctx, c, target, body, requested, mapped, unified.Anthropic, auxiliary)
		}
	}

	return textattempt.New(b)
}

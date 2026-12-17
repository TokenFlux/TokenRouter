package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/textattempt"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// gateway_openai_attempts.go constructs shared OpenAI attempt bindings and
// their text runtime.
// HTTP and WebSocket text attempts share OpenAI concurrency, moderation, and
// completion support. Assembly uses selected platform executors when available,
// then lets the unified executor replace forwarding callbacks. Cross-platform
// attempts use the same support and recorder.

// provideOpenAIAttemptBindings assembles shared OpenAI attempt support and
// platform callbacks. Optional source and unified executors provide forwarding;
// unified overrides source forwarding and client-policy methods when both
// exist. Destination fallback requires keys, funding, and planner, and
// completion retains the supplied OpenAI recorder.
func provideOpenAIAttemptBindings(
	source *gatewayhttp.OpenAIResponsesExecutor,
	keys *apikey.APIKeyService,
	resources *gatewayhttp.OpenAIHTTPResources,
	cyber *gatewayhttp.CyberHandler,
	rules *errorpolicy.ErrorPassthroughService,
	moderator *moderation.ContentModerationService,
	records GatewayCompletionRecorders,
	worker *completion.UsageRecordWorkerPool, availability *gatewayModelAvailability, choices *selection.Compatible,
	unified *gatewayhttp.UnifiedTextExecutor,
	generic *selection.Generic,
	funding *admission.FundingAdmission, subscriptions *billing.SubscriptionService, planner *gatewaycapture.RoutePlanner, cache session.GatewayCache,
) textattempt.Bindings {
	support := &attemptsupport.Support{Rules: rules, Cyber: cyber, Submission: gatewayhttp.NewCompletionSubmission(worker, true)}
	if resources != nil {
		support.Concurrency = resources.Concurrency
	}
	if keys != nil {
		support.Quota = keys
	}
	if moderator != nil {
		support.Moderation = moderator
	}
	b := textattempt.Bindings{Support: support, Recorder: records.OpenAI, NativeRecorder: records.Forward}
	if keys != nil && funding != nil && planner != nil {
		b.Fallback = textattempt.GroupFallbackPorts{
			Plan:    planner.PlanKey,
			Resolve: provideRuntimeGroupFallbackResolver(keys, funding, subscriptions, cache),
		}
	}

	if s := source; s != nil {
		b.Forward.EnforceOpenAIClientPolicyForRequest = s.Requests.EnforceClient
		b.Forward.Forward = s.Forward
		b.Forward.ForwardAsAnthropic = s.Text.Messages
		b.Forward.ForwardAsChatCompletions = s.Text.Chat
		b.Forward.MatchOpenAITLSFingerprintRouterForRequest = s.Requests.MatchTLS
		b.Forward.ReplaceModelInBody = openaiwire.ReplaceModelInBody
		b.Selection.UpdateCodexUsageSnapshotFromHeaders = s.Text.CodexUsage.Headers
	}
	if generic != nil {
		b.Selection.SingleProviderGroup = generic.IsSingleAntigravityProviderGroup
		b.Sessions = textattempt.SessionPorts{New: generic.NewSessionAttempts, Track: generic.TrackSessionAttempt, IncrementRPM: generic.IncrementProviderRPM}
	}
	if unified != nil {
		b.Pricing = unified.Pricing
		b.CostGuard = unified.CostGuard
		b.Forward.ForwardGeminiConverted = func(ctx context.Context, c *gin.Context, target *gatewaycapture.ExecutionProvider, body []byte, cache, requested, mapped string, stream bool) (*forward.OpenAIResult, error) {
			return unified.GenerateContent(ctx, c, target, body, cache, requested, mapped, stream)
		}
		if unified.Antigravity != nil {
			b.Forward.ForwardAntigravityGemini = unified.Antigravity.ForwardGemini
			b.Forward.WriteMappedClaudeError = unified.Antigravity.WriteMappedClaudeError
		}
		if unified.Gemini != nil {
			b.Forward.ForwardGeminiNative = unified.Gemini.ForwardNative
			if unified.Gemini.Runtime != nil {
				b.Forward.GeminiAttributes = unified.Gemini.Runtime.Attributes
			}
		}
		b.Forward.Images = unified.Images
		b.Forward.Forward = unified.Responses
		b.Forward.ForwardAsAnthropic = unified.Messages
		b.Forward.ForwardAsChatCompletions = unified.Chat
		b.Forward.EnforceOpenAIClientPolicyForRequest = unified.EnforceClient
	}
	if choices != nil {
		b.Sessions.StickyProviderID = choices.StickyProviderID
		support.Sticky = choices
		b.Selection.ObserveOpenAIProviderHealthFailure = choices.ObserveOpenAIProviderHealthFailure
		b.Selection.RecordOpenAIProviderSwitchForSelection = choices.RecordOpenAIProviderSwitchForSelection
		b.Selection.ReportOpenAIProviderScheduleResult = func(a *gatewaycapture.ExecutionProvider, model string, success bool, first *int, errs ...error) bool {
			return choices.ReportOpenAIProviderScheduleResult(a, model, success, first, errs...)
		}
		b.Selection.SelectProviderWithSchedulerForCapability = choices.SelectProviderWithSchedulerForCapability
		b.Selection.SelectText = choices.SelectText
		b.Selection.SelectImages = choices.SelectProviderWithSchedulerForImages
		b.Selection.RecordSwitch = choices.RecordOpenAIProviderSwitch
		b.Selection.ReportSelection = choices.ReportOpenAIProviderScheduleResultForSelection
	}

	if availability != nil {
		b.Diagnoser = availability.Compatible
		b.ResolvedDiagnoser = availability.Resolved
	}
	return b
}

// provideOpenAITextAttemptRuntime creates text attempt state from the assembled
// bindings.
func provideOpenAITextAttemptRuntime(b textattempt.Bindings, digest *session.DigestSessionStore, cooldown *provider.RetryCooldown, unified *gatewayhttp.UnifiedTextExecutor, auxiliary *gatewayhttp.OpenAIAuxiliary) *textattempt.Runtime {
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

// provideTransportBindings limits media and WS to shared transport services.
// Text request state and group recovery remain owned by the text runtime.
func provideTransportBindings(b textattempt.Bindings) attemptsupport.Bindings {
	return attemptsupport.Bindings{
		Support: b.Support, Recorder: b.Recorder, Diagnoser: b.Diagnoser,
		Forward: attemptsupport.ForwardPorts{
			Images:                              b.Forward.Images,
			EnforceOpenAIClientPolicyForRequest: b.Forward.EnforceOpenAIClientPolicyForRequest,
			MatchOpenAITLSFingerprintRouterForRequest: b.Forward.MatchOpenAITLSFingerprintRouterForRequest,
			ReplaceModelInBody:                        b.Forward.ReplaceModelInBody,
		},
		Selection: attemptsupport.SelectionPorts{
			SelectImages:                             b.Selection.SelectImages,
			RecordSwitch:                             b.Selection.RecordSwitch,
			ReportSelection:                          b.Selection.ReportSelection,
			ObserveOpenAIProviderHealthFailure:       b.Selection.ObserveOpenAIProviderHealthFailure,
			RecordOpenAIProviderSwitchForSelection:   b.Selection.RecordOpenAIProviderSwitchForSelection,
			ReportOpenAIProviderScheduleResult:       b.Selection.ReportOpenAIProviderScheduleResult,
			SelectProviderWithSchedulerForCapability: b.Selection.SelectProviderWithSchedulerForCapability,
			UpdateCodexUsageSnapshotFromHeaders:      b.Selection.UpdateCodexUsageSnapshotFromHeaders,
		},
	}
}

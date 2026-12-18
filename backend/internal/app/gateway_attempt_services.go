package app

import (
	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// gateway_attempt_services.go binds operations shared by HTTP, media and WS.
// Consumers keep their own request state, execution policies and lifetimes.

// provideTransportBindings exposes service references independent of text execution.
func provideTransportBindings(
	source *gatewayhttp.OpenAIResponsesExecutor,
	keys *apikey.APIKeyService,
	resources *gatewayhttp.OpenAIHTTPResources,
	cyber *gatewayhttp.CyberHandler,
	rules *errorpolicy.ErrorPassthroughService,
	moderator *moderation.ContentModerationService,
	records GatewayCompletionRecorders,
	worker *completion.UsageRecordWorkerPool, availability *gatewayModelAvailability, choices *selection.Compatible,
	unified *gatewayhttp.UnifiedTextExecutor,
) attemptsupport.Bindings {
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

	b := attemptsupport.Bindings{Support: support, Recorder: records.OpenAI}
	if s := source; s != nil {
		b.Forward.EnforceOpenAIClientPolicyForRequest = s.Requests.EnforceClient
		b.Forward.MatchOpenAITLSFingerprintRouterForRequest = s.Requests.MatchTLS
		b.Forward.ReplaceModelInBody = openaiwire.ReplaceModelInBody
		b.Selection.UpdateCodexUsageSnapshotFromHeaders = s.Text.CodexUsage.Headers
	}

	if unified != nil {
		b.Forward.Images = unified.Images
		b.Forward.EnforceOpenAIClientPolicyForRequest = unified.EnforceClient
	}
	if choices != nil {
		support.Sticky = choices
		b.Selection.ObserveOpenAIProviderHealthFailure = choices.ObserveOpenAIProviderHealthFailure
		b.Selection.RecordOpenAIProviderSwitchForSelection = choices.RecordOpenAIProviderSwitchForSelection
		b.Selection.ReportOpenAIProviderScheduleResult = func(a *gatewaycapture.ExecutionProvider, model string, success bool, first *int, errs ...error) bool {
			return choices.ReportOpenAIProviderScheduleResult(a, model, success, first, errs...)
		}
		b.Selection.SelectProviderWithSchedulerForCapability = choices.SelectProviderWithSchedulerForCapability
		b.Selection.BoundVideo = choices.BoundVideo
		b.Selection.SelectImages = choices.SelectProviderWithSchedulerForImages
		b.Selection.RecordSwitch = choices.RecordOpenAIProviderSwitch
		b.Selection.ReportSelection = choices.ReportOpenAIProviderScheduleResultForSelection
	}

	if availability != nil {
		b.Diagnoser = availability.Compatible
	}
	return b
}

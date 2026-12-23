package app

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// gateway_attempt_services.go binds operations shared by HTTP, media and WS.
// Consumers keep their own request state, execution policies and lifetimes.

// transportBindings is local to application assembly. Business handlers
// receive just the concrete operations they use, never the whole graph.
type transportBindings struct {
	Support          *gatewayhttp.AttemptResources
	Recorder         *completion.Recorder
	Policy           gatewayhttp.ClientPolicy
	Choices          *selection.Compatible
	Images           *gatewayexchange.ImageConversion
	Diagnoser        routing.ModelAvailabilityDiagnoser
	UpdateCodexUsage func(context.Context, int64, http.Header)
}

// provideTransportBindings exposes service references independent of text execution.
func provideTransportBindings(
	source *gatewayexchange.OpenAIResponsesExecutor,
	keys *apikey.APIKeyService,
	resources *gatewayhttp.OpenAIHTTPResources,
	cyber *gatewayhttp.CyberHandler,
	rules *errorpolicy.ErrorPassthroughService,
	moderator *moderation.ContentModerationService,
	records GatewayCompletionRecorders,
	worker *completion.UsageRecordWorkerPool, availability *gatewayModelAvailability, choices *selection.Compatible,
	unified *gatewayexchange.UnifiedTextExecutor,
) transportBindings {
	support := &gatewayhttp.AttemptResources{Rules: rules, Cyber: cyber, Submission: gatewayhttp.NewCompletionSubmission(worker, true)}
	if resources != nil {
		support.Concurrency = resources.Concurrency
	}
	if keys != nil {
		support.Quota = keys
	}
	if moderator != nil {
		support.Moderation = moderator
	}

	b := transportBindings{Support: support, Recorder: records.OpenAI, Choices: choices}
	if s := source; s != nil {
		b.Policy.EnforceClient = s.Requests.EnforceClient
		b.Policy.MatchTLS = s.Requests.MatchTLS
		b.UpdateCodexUsage = s.Text.CodexUsage.Headers
	}

	if unified != nil {
		b.Images = unified.Images
		b.Policy.EnforceClient = unified.EnforceClient
	}
	if choices != nil {
		support.Sticky = choices
	}

	if availability != nil {
		b.Diagnoser = availability.Compatible
	}
	return b
}

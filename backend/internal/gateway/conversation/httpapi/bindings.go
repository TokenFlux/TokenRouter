package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// bindings.go binds admitted HTTP resources and selected platform operations.

// ForwardPorts binds synchronous selected-provider execution and request
// preparation callbacks.
type ForwardPorts struct {
	ForwardAntigravityGemini func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, string, string, bool, []byte, ...conversation.GeminiSessionOption) (*gatewayexecution.NativeResult, error)
	ForwardGeminiNative      func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error)

	ForwardGeminiCountTokens func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, string, string) error
	GeminiAttributes         *routing.ModelAttributeService

	Policy   gatewayhttp.ClientPolicy
	Exchange func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, gatewayexchange.TextExchange) (*gatewayexecution.Observation, error)
	// ReplaceModelInBody prepares model-rewritten request bytes. The
	// request-local mapped-body cache retains returned storage and its
	// consumers treat those bytes as immutable.
	ReplaceModelInBody func(body []byte, newModel string) []byte
}

// SelectionPorts binds compatible selection, scheduling feedback, and quota
// observations.
type SelectionPorts struct {
	TempUnschedule func(context.Context, int64, *failover.UpstreamFailoverError)

	// selection-specific schedule feedback callback
	ReportSelection func(*gatewaycapture.SelectionResult, int64, string, bool, *int)

	// ObserveOpenAIProviderHealthFailure records classified
	// selected-provider failure observations. Retry readiness invokes it
	// when output has already ended replay eligibility.
	ObserveOpenAIProviderHealthFailure func(ctx context.Context, provider *gatewaycapture.ExecutionProvider, observedErr error) bool
	// RecordOpenAIProviderSwitchForSelection records a provider switch
	// using the captured selection. Switched invokes it after abandoning
	// the prior provider's session registration.
	RecordOpenAIProviderSwitchForSelection func(selection *gatewaycapture.SelectionResult)
	SelectText                             func(context.Context, selection.TextRequest) (*gatewaycapture.SelectionResult, scheduler.PlatformDecision, error)

	// UpdateCodexUsageSnapshotFromHeaders observes successful
	// OAuth response headers. It updates provider quota snapshots
	// independently of generation completion settlement.
	UpdateCodexUsageSnapshotFromHeaders func(ctx context.Context, providerID int64, headers http.Header)
}

// AttemptBindings supplies app-owned services and platform callbacks for text-attempt
// runtime construction.
type AttemptBindings struct {
	// request session tracking callbacks
	Sessions SessionPorts
	// selected platform forwarding callbacks
	Forward ForwardPorts
	// provider selection and feedback callbacks
	Selection SelectionPorts
	// shared HTTP attempt helpers
	Support *gatewayhttp.AttemptResources
	// shared usage completion recorder
	Recorder *completion.Recorder
	// compatibility model availability reader
	Diagnoser routing.ModelAvailabilityDiagnoser
	// routed model availability reader
	ResolvedDiagnoser routing.ModelAvailabilityDiagnoser
}

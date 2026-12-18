package attemptsupport

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// bindings.go supplies selection, client policy and completion services to media and WS adapters.

// ForwardPorts binds synchronous selected-provider execution and request
// preparation callbacks.
type ForwardPorts struct {
	Images *gatewayhttp.ImageConversion // cross-protocol image execution
	// EnforceOpenAIClientPolicyForRequest checks the selected client's
	// eligibility before forwarding. A failure can write HTTP output and
	// ends this attempted exchange.
	EnforceOpenAIClientPolicyForRequest func(ctx context.Context, c *gin.Context, provider *gatewaycapture.ExecutionProvider, body []byte, tlsRouterMatch egress.TLSFingerprintRouterMatchResult) error
	// MatchOpenAITLSFingerprintRouterForRequest resolves the chosen
	// provider's TLS route from current HTTP client metadata before request
	// construction.
	MatchOpenAITLSFingerprintRouterForRequest func(c *gin.Context, provider *gatewaycapture.ExecutionProvider) egress.TLSFingerprintRouterMatchResult
	// ReplaceModelInBody prepares model-rewritten request bytes. The
	// request- local mapped-body cache retains returned storage and its
	// consumers treat those bytes as immutable.
	ReplaceModelInBody func(body []byte, newModel string) []byte
}

// SelectionPorts binds compatible selection, scheduling feedback, and quota
// observations.
type SelectionPorts struct {
	// BoundVideo loads one saved task owner without consulting affinity.
	BoundVideo func(context.Context, *int64, int64) (*gatewaycapture.SelectionResult, error)
	// image capability selector callback
	SelectImages func(context.Context, *int64, string, string, map[int64]struct{}) (*gatewaycapture.SelectionResult, scheduler.PlatformDecision, error)
	// provider switch metric callback
	RecordSwitch func()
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
	// ReportOpenAIProviderScheduleResult reports model-specific success or
	// failure with optional TTFT latency. Callers supply the final
	// scheduling-model identity for the current attempt.
	ReportOpenAIProviderScheduleResult func(providerOrID *gatewaycapture.ExecutionProvider, model string, success bool, ttftMs *int, observedErr ...error) bool
	// SelectProviderWithSchedulerForCapability resolves the requested model
	// under capability and transport constraints. Returned acquisition or
	// wait metadata is consumed by the slot adapter.
	SelectProviderWithSchedulerForCapability SelectProvider
	// UpdateCodexUsageSnapshotFromHeaders observes successful
	// OAuth response headers. It updates provider quota snapshots
	// independently of generation completion settlement.
	UpdateCodexUsageSnapshotFromHeaders func(ctx context.Context, providerID int64, headers http.Header)
}

// Bindings pairs request preparation with the corresponding scheduler and recorder.
type Bindings struct {
	Forward   ForwardPorts
	Selection SelectionPorts
	Support   *Support
	Recorder  *completion.Recorder
	Diagnoser routing.ModelAvailabilityDiagnoser
}

// SelectProvider resolves non-text endpoint constraints for media and WS.
type SelectProvider func(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport egress.OpenAIUpstreamTransport,
	requiredCapability providercore.OpenAIEndpointCapability,
	requireCompact bool,
	previousResponseCanMove bool,
	platformOverride ...string,
) (*gatewaycapture.SelectionResult, scheduler.PlatformDecision, error)

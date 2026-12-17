package openaiattempt

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// bindings.go binds shared forwarding, scheduling and completion services for
// text attempts.
// Text attempts invoke shared platform callbacks for the provider already
// selected by the text loop. Runtime construction normalizes attemptsupport.Support once on
// Bindings; Open then creates the request-local state that uses those
// references during serial provider attempts.

// ForwardPorts binds synchronous selected-provider execution and request
// preparation callbacks.
type ForwardPorts struct {
	Images *gatewayhttp.ImageConversion // cross-protocol image execution
	// EnforceOpenAIClientPolicyForRequest checks the selected client's
	// eligibility before forwarding. A failure can write HTTP output and
	// ends this attempted exchange.
	EnforceOpenAIClientPolicyForRequest func(ctx context.Context, c *gin.Context, provider *gatewaycapture.ExecutionProvider, body []byte, tlsRouterMatch egress.TLSFingerprintRouterMatchResult) error
	// Forward executes a selected Responses provider and returns
	// result/error observations for the text loop's completion and recovery
	// decisions.
	Forward func(ctx context.Context, c *gin.Context, provider *gatewaycapture.ExecutionProvider, body []byte) (*forwardcore.OpenAIResult, error)
	// ForwardAsAnthropic executes selected-provider Messages output using
	// the request's prompt-cache identity and already derived
	// provider-layer model.
	ForwardAsAnthropic func(ctx context.Context, c *gin.Context, provider *gatewaycapture.ExecutionProvider, body []byte, promptCacheKey, defaultMappedModel string, tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult) (*forwardcore.OpenAIResult, error)
	// ForwardAsChatCompletions executes selected-provider Chat output with
	// the supplied prompt-cache identity. Its result can contain usage
	// despite an execution error.
	ForwardAsChatCompletions func(
		ctx context.Context,
		c *gin.Context,
		provider *gatewaycapture.ExecutionProvider,
		body []byte,
		promptCacheKey string,
		defaultMappedModel string,
		tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
	) (*forwardcore.OpenAIResult, error)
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
	SelectProviderWithSchedulerForCapability func(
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
	// SelectProviderWithSchedulerForCapabilityAndRoutingModel separates
	// client and routed models for Messages selection. Its returned target
	// and resource metadata belong to the current serial attempt.
	SelectProviderWithSchedulerForCapabilityAndRoutingModel func(
		ctx context.Context,
		groupID *int64,
		previousResponseID string,
		sessionHash string,
		requestedModel string,
		routingModel string,
		excludedIDs map[int64]struct{},
		requiredTransport egress.OpenAIUpstreamTransport,
		requiredCapability providercore.OpenAIEndpointCapability,
		requireCompact bool,
		previousResponseCanMove bool,
		platformOverride ...string,
	) (*gatewaycapture.SelectionResult, scheduler.PlatformDecision, error)
	// UpdateCodexUsageSnapshotFromHeaders observes successful
	// OAuth response headers. It updates provider quota snapshots
	// independently of generation completion settlement.
	UpdateCodexUsageSnapshotFromHeaders func(ctx context.Context, providerID int64, headers http.Header)
}

// Bindings supplies app-owned services and platform callbacks for text-attempt
// runtime construction.
type Bindings struct {
	// authorized group switch callbacks
	Fallback GroupFallbackPorts
	// request session tracking callbacks
	Sessions SessionPorts
	// selected platform forwarding callbacks
	Forward ForwardPorts
	// provider selection and feedback callbacks
	Selection SelectionPorts
	// shared HTTP attempt helpers
	Support *attemptsupport.Support
	// shared usage completion recorder
	Recorder *completion.Recorder
	// compatibility model availability reader
	Diagnoser routing.ModelAvailabilityDiagnoser
	// routed model availability reader
	ResolvedDiagnoser routing.ModelAvailabilityDiagnoser
}

// New normalizes shared attempt bindings into a reusable runtime. A nil attemptsupport.Support
// field receives a zero-value attemptsupport.Support so helper methods remain callable across
// partial bindings; Open creates fresh request state while completion
// submission uses attemptsupport.Support's image-count policy.
func New(b Bindings) *Runtime {
	if b.Support == nil {
		b.Support = &attemptsupport.Support{}
	}
	return &Runtime{bindings: b}
}

// support returns the bound HTTP attempt helper for the active request bridge.
// When a bridge was constructed without attemptsupport.Support, it returns a zero-value
// attemptsupport.Support so terminal error and moderation helpers remain safe to call.
func (b *responsesAttemptBridge) support() *attemptsupport.Support {
	if b.bindings.Support != nil {
		return b.bindings.Support
	}
	return &attemptsupport.Support{}
}

// submitUsageRecordTask submits captured completion work under attemptsupport.Support's
// image-count mandatory-fallback policy. Callers snapshot mutable request and
// result values before invoking this helper; positive observed image counts
// mark submission mandatory when the worker queue rejects admission.
func (b *responsesAttemptBridge) submitUsageRecordTask(result *forwardcore.OpenAIResult, task completion.UsageRecordTask) {
	images := 0
	if result != nil {
		images = result.ImageCount
	}
	b.support().Submission.SubmitImages(gatewayhttp.CompletionContext(b.c), images, task)
}

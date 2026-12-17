package textattempt

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// bindings.go binds admitted HTTP resources and selected platform operations.

// ForwardPorts binds synchronous selected-provider execution and request
// preparation callbacks.
type ForwardPorts struct {
	ForwardAntigravityGemini func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, string, string, bool, []byte, ...forwardcore.GeminiSessionOption) (*forwardcore.MessagesResult, error)
	ForwardGeminiNative      func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, string, string, bool, []byte) (*forwardcore.MessagesResult, error)
	ForwardGeminiConverted   func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, string, string, string, bool) (*forwardcore.OpenAIResult, error)
	ForwardGeminiCountTokens func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, string, string) error
	WriteMappedClaudeError   func(*gin.Context, *gatewaycapture.ExecutionProvider, int, string, []byte) error
	SaveGeminiSession        func(context.Context, int64, string, string, string, int64, string) error
	GeminiAttributes         *routing.ModelAttributeService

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
	SingleProviderGroup func(context.Context, *int64) bool
	TempUnschedule      func(context.Context, int64, *forwardcore.UpstreamFailoverError)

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
	ReportOpenAIProviderScheduleResult       func(providerOrID *gatewaycapture.ExecutionProvider, model string, success bool, ttftMs *int, observedErr ...error) bool
	SelectText                               func(context.Context, selection.TextRequest) (*gatewaycapture.SelectionResult, scheduler.PlatformDecision, error)
	SelectProviderWithSchedulerForCapability attemptsupport.SelectProvider
	// UpdateCodexUsageSnapshotFromHeaders observes successful
	// OAuth response headers. It updates provider quota snapshots
	// independently of generation completion settlement.
	UpdateCodexUsageSnapshotFromHeaders func(ctx context.Context, providerID int64, headers http.Header)
}

// Bindings supplies app-owned services and platform callbacks for text-attempt
// runtime construction.
type Bindings struct {
	NativeRecorder *completion.Recorder
	Pricing        *admission.ModelPricing
	CostGuard      *admission.ChatCostGuard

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

func (b *textSession) support() *attemptsupport.Support {
	if b.bindings.Support != nil {
		return b.bindings.Support
	}
	return &attemptsupport.Support{}
}

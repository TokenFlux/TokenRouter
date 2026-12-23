package httpapi

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// provider_attempt.go shares provider-slot ownership, serving identity and
// response evidence across standalone operations and conversation transports.

// ClientPolicy resolves the selected transport and checks the caller before dispatch.
type ClientPolicy struct {
	MatchTLS      func(*gin.Context, *gatewayprovider.ExecutionProvider) egress.TLSFingerprintRouterMatchResult
	EnforceClient func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, egress.TLSFingerprintRouterMatchResult) error
}

// AttemptResources holds the resources shared by selected provider attempts.
type AttemptResources struct {
	Concurrency *ConcurrencyHelper                   // shared selected-slot admission helper
	Sticky      SlotStickyBinder                     // selected-provider affinity write service
	Rules       *errorpolicy.ErrorPassthroughService // optional terminal error-rule matcher
	Cyber       *CyberHandler                        // request Cyber-policy recording service
	Quota       completion.AuthInvalidator           // captured Key quota update service
	Moderation  ModerationPort                       // upstream warning moderation recorder
	Submission  CompletionSubmission                 // shared completion task submission service
}

// OpenAIProviderScheduleModel chooses the model used for selected-provider
// scheduling feedback. It prefers a nonblank result upstream model, then a
// string Ops observation, then provider policy applied to forwardModel with the
// Compact requirement.
func OpenAIProviderScheduleModel(c *gin.Context, provider *gatewayprovider.ExecutionProvider, forwardModel string, requireCompact bool, result *gatewayexecution.Observation) string {
	if result != nil {
		if actual := strings.TrimSpace(result.UpstreamModel); actual != "" {
			return actual
		}
	}
	if actual := GetOpsUpstreamModel(c); actual != "" {
		return actual
	}
	policy := gatewayprovider.ExecutionModelPolicy(provider)
	if c != nil && c.Request != nil {
		policy = policy.WithContext(c.Request.Context())
	}
	return policy.OpenAIUpstream(forwardModel, requireCompact)
}

// AppendOpenAIProviderProxyLogFields appends selected proxy ID, name, host, and
// port observations. A missing loaded proxy can supply its reference ID alone;
// missing provider returns fields unchanged. Appending can reuse the caller's
// slice storage, and credentials are excluded from the fields constructed here.
func AppendOpenAIProviderProxyLogFields(fields []zap.Field, provider *gatewayprovider.ExecutionProvider) []zap.Field {
	if provider == nil {
		return fields
	}
	if provider.Record.Proxy != nil {
		return append(fields,
			zap.Int64("proxy_id", provider.Record.Proxy.ID),
			zap.String("proxy_name", provider.Record.Proxy.Name),
			zap.String("proxy_host", provider.Record.Proxy.Host),
			zap.Int("proxy_port", provider.Record.Proxy.Port),
		)
	}
	if provider.Record.ProxyID != nil {
		return append(fields, zap.Int64p("proxy_id", provider.Record.ProxyID))
	}
	return fields
}

// AcquireOpenAIProviderSlot adopts or waits for the selected provider's
// capacity. Callers supply the active request, stream marker, logger, and
// shared concurrency services. A nil error writer selects OpenAI output;
// returned cleanup is owned by forwarding, with Qoder streams retained until
// explicit completion cleanup.
func (h *AttemptResources) AcquireOpenAIProviderSlot(
	c *gin.Context,
	groupID *int64,
	sessionHash string,
	selection *gatewayprovider.SelectionResult,
	reqStream bool,
	streamStarted *bool,
	reqLog *zap.Logger,
	writeError func(int, string, string, string),
) (func(), bool) {
	if writeError == nil {
		writeError = func(status int, errType, code, message string) {
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, message, *streamStarted, false)
		}
	}
	var projected *SelectedProviderSlot
	// Qoder streaming reads tail usage after client cancellation. Pass its
	// completion-release choice to the common slot adapter while other
	// attempts use cancellation cleanup.
	if selection != nil && selection.Provider != nil {
		projected = &SelectedProviderSlot{
			CompleteBeforeRelease: reqStream && selection.Provider.Record.Platform == capability.PlatformQoder,
			ProviderID:            selection.Provider.Record.ID,
			Acquired:              selection.Acquired,
			PreserveStickyBinding: selection.PreserveStickyBinding,
			ReleaseFunc:           selection.ReleaseFunc,
			WaitPlan:              selection.WaitPlan,
		}
	}
	if h == nil {
		h = &AttemptResources{}
	}
	return AcquireSelectedProviderSlot(c, groupID, sessionHash, projected, reqStream, streamStarted, reqLog, writeError, h.Concurrency, h.Sticky, ProviderSlotHooks{Acquired: MarkOpsProviderSlotAcquired, CapacityLimited: MarkOpsRoutingCapacityLimited})
}

// EnsureOpenAIPoolModeSessionHash supplies a sticky seed when pool retries lack
// one. Existing nonempty hashes and nonpool providers pass through. A new
// UUID-based request key is returned for an unbound pool provider so later
// retries can reuse it.
func EnsureOpenAIPoolModeSessionHash(sessionHash string, provider *gatewayprovider.ExecutionProvider) string {
	if sessionHash != "" || provider == nil || !provider.View().IsPoolMode() {
		return sessionHash
	}
	// Create the seed once when the attempt first lacks a pool identity.
	// Its returned value is retained by the request bridge for subsequent
	// same-provider selections.
	return "openai-pool-retry-" + uuid.NewString()
}

// ResolveOpenAIUpstreamEndpoint chooses endpoint metadata for compatible
// execution completion. It prefers a nonblank result endpoint, then recorded
// actual attempt context, then the selected provider's platform default.
// Callers supply a provider for that last path.
func ResolveOpenAIUpstreamEndpoint(c *gin.Context, provider *gatewayprovider.ExecutionProvider, result *gatewayexecution.Observation) string {
	if result != nil {
		if endpoint := strings.TrimSpace(result.UpstreamEndpoint); endpoint != "" {
			return endpoint
		}
	}
	if endpoint := GetActualOpenAIUpstreamEndpoint(c); endpoint != "" {
		return endpoint
	}
	return GetUpstreamEndpoint(c, provider.Record.Platform)
}

// RecordResponseLatency excludes upstream wait only when the request and
// response clocks leave a positive interval for local processing.
func RecordResponseLatency(c *gin.Context, elapsed int64) {
	if ms := GetOpsLatencyMs(c, OpsUpstreamLatencyMsKey); ms != nil && *ms > 0 && elapsed > *ms {
		elapsed -= *ms
	}
	SetOpsLatencyMs(c, OpsResponseLatencyMsKey, elapsed)
}

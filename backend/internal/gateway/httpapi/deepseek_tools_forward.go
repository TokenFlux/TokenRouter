package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_forward.go executes DeepSeek standalone Search and Fetch
// exchanges and applies tool-specific error, health, and failover policies.
// Standalone Search and Fetch requests have no model parameter and bypass model
// mapping and token-pricing preflight. Successful HTTP 200 responses are
// delivered directly to the client with billable operation counts computed from
// the response payload.
//
// Upstream HTTP failures follow DeepSeek's tool semantics: client validation
// and target-site Fetch errors (400, 403, 404, 413) pass through without
// failover or provider health penalties; 402 triggers DeepSeek's balance
// cooldown and failover; 429 fails over without triggering global model
// cooldowns because tool QPS and per-domain Fetch limits are separate from
// model concurrency.

// DeepSeekToolsExecutor runs one standalone DeepSeek Search or Fetch attempt.
type DeepSeekToolsExecutor struct {
	// Transport executes upstream HTTP requests for selected DeepSeek providers.
	// Forward fails locally with HTTP 503 when Transport is nil.
	Transport httpclient.UpstreamTransport
	// URLPolicy validates configured DeepSeek base URLs before sending requests.
	URLPolicy egress.OperatorURLPolicy
	// HeaderFilter selects permitted upstream response headers copied to clients.
	HeaderFilter *egress.CompiledHeaderFilter
	// ReadLimit bounds buffered upstream response bytes; nonpositive values use
	// deepseek's default 16 MiB cap.
	ReadLimit int64
	// Health records provider-side failures (such as 401, 402, or 5xx) when
	// non-nil; nil leaves failover classification without state persistence.
	Health *provideradapter.UpstreamHealth
	// Enter optionally tracks active upstream exchanges during graceful shutdown.
	Enter func() (func(), error)
}

// Forward validates the selected DeepSeek API-key provider, executes one
// standalone Search or Fetch request, and classifies upstream failures for
// failover or client passthrough. Served responses return their billable counts
// even if downstream writing fails so completion recording still runs.
//
// Non-2xx upstream responses are classified by deepseek.ClassifyToolHTTPError:
// client/target errors pass through directly, provider faults update health
// before returning UpstreamFailoverError, and tool 429 responses fail over
// without applying global model cooldowns. Transport errors on active requests
// return a 502 UpstreamFailoverError.
func (s *DeepSeekToolsExecutor) Forward(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, kind deepseek.ToolKind, body []byte) (deepseek.ToolResult, error) {
	var result deepseek.ToolResult
	if s == nil || s.Transport == nil {
		DefaultOpenAIErrorOutput().WriteError(c, http.StatusServiceUnavailable, "api_error", "DeepSeek tools execution is not configured")
		return result, errors.New("DeepSeek tools execution is not configured")
	}
	if target == nil || target.Record.Platform != provider.PlatformDeepseek || target.Record.Type != provider.ProviderTypeAPIKey {
		return result, errors.New("DeepSeek API key provider is required")
	}
	selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return result, err
	}
	token := strings.TrimSpace(selected.View().GetCredential("api_key"))
	if token == "" {
		return result, errors.New("DeepSeek API key is not configured")
	}
	base, err := s.URLPolicy.Validate((provider.ProtocolTarget{Record: selected.View(), Protocol: kind.ProtocolID()}).BaseURL())
	if err != nil {
		return result, err
	}
	endpointURL := deepseek.ToolEndpointURL(base, kind)
	logicalModel := kind.LogicalModel()
	SetOpsUpstreamModel(c, logicalModel)
	SetActualUpstreamEndpoint(c, kind.EndpointPath())

	proxy := ""
	if selected.Record.Proxy != nil {
		proxy = selected.Record.Proxy.URL()
	}
	toolTarget := &deepseek.ToolTarget{
		ProviderID: selected.Record.ID,
		URL:        endpointURL,
		Token:      token,
		ReadLimit:  s.ReadLimit,
		Enter:      s.Enter,
		ApplyHeaders: func(h http.Header) {
			gatewayprovider.ApplyExecutionHeadersWithModel(ctx, selected, logicalModel, h)
			gatewayprovider.FinalizeRequestHeaders(selected, endpointURL, clientHeaderReader(c), h)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			return s.Transport.Do(req, proxy, selected.Record.ID, selected.Record.Concurrency)
		},
		WriteHeaders: func(out, in http.Header) {
			egressprovider.WriteFilteredHeaders(out, in, s.HeaderFilter)
		},
	}

	result, err = (deepseek.ToolExecutor{}).Execute(ctx, kind, toolTarget, body, NewResponseSink(c))
	// Ops stores whole milliseconds, discarding submillisecond attempt timing.
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, result.Duration.Milliseconds())
	if result.Served {
		return result, err
	}
	if failure, ok := errors.AsType[*deepseek.HTTPError](err); ok {
		AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
			Platform:           selected.Record.Platform,
			ProviderID:         selected.Record.ID,
			ProviderName:       selected.Record.Name,
			UpstreamStatusCode: failure.Status,
			UpstreamRequestID:  failure.Header.Get("x-request-id"),
			Kind:               "upstream_error",
			Message:            failure.Error(),
		})
		decision := deepseek.ClassifyToolHTTPError(failure.Status)
		if !decision.Failover && !decision.RecordHealth {
			// Client validation and target-site Fetch errors (400, 403, 404, 413)
			// belong to the requested query or URL rather than provider health.
			s.writeUpstreamError(c, selected.Record.Platform, failure)
			return result, err
		}
		healthDecision := provider.ErrorDecisionWithoutPersistence(selected.View(), failure.Status)
		if decision.RecordHealth && s.Health != nil {
			// Persist provider health updates under a detached short budget so
			// client cancellation does not drop 401/402/5xx state transitions.
			stateCtx, cancel := provideradapter.ProviderStateContext(ctx)
			healthDecision = s.Health.ApplyUpstreamError(stateCtx, selected.View(), provideradapter.HealthObservation{
				Status:         failure.Status,
				Headers:        failure.Header,
				Body:           failure.Body,
				Model:          logicalModel,
				ModelProvided:  true,
				EffectiveModel: logicalModel,
			})
			cancel()
		}
		if decision.Failover && !healthDecision.ShouldReturnGenericError() {
			// Require the provider to remain schedulable and eligible under pool retry
			// rules before scheduling a same-provider retry.
			retryable := !healthDecision.StopScheduling &&
				!decision.BalanceCooldown &&
				healthDecision.RetryableOnSameProvider(selected.View(), failure.Status)
			retryFailure := &forward.UpstreamFailoverError{
				Platform:                selected.Record.Platform,
				StatusCode:              failure.Status,
				ResponseBody:            failure.Body,
				ResponseHeaders:         failure.Header.Clone(),
				RetryableOnSameProvider: retryable,
			}
			if retryFailure.RetryableOnSameProvider {
				if reset := upstream.RetryAfterResetTime(failure.Header, time.Now()); reset != nil {
					retryFailure.SameProviderRetryDelay = max(failover.SameProviderRetryDelay, time.Until(*reset))
				}
			}
			return result, retryFailure
		}
		if healthDecision.ShouldReturnGenericError() {
			DefaultOpenAIErrorOutput().WriteError(c, http.StatusInternalServerError, "upstream_error", "Upstream request failed")
			return result, err
		}
		s.writeUpstreamError(c, selected.Record.Platform, failure)
		return result, err
	}
	// Active transport failures did not deliver output and can switch providers.
	if result.FailureClass == "transport" && ctx.Err() == nil {
		return result, &forward.UpstreamFailoverError{Platform: selected.Record.Platform, StatusCode: http.StatusBadGateway}
	}
	return result, err
}

// writeUpstreamError forwards a buffered DeepSeek tool error response after
// copying filtered headers and checking administrator passthrough rules.
func (s *DeepSeekToolsExecutor) writeUpstreamError(c *gin.Context, platform string, failure *deepseek.HTTPError) {
	if c.Writer.Written() {
		return
	}
	egressprovider.WriteFilteredHeaders(c.Writer.Header(), failure.Header, s.HeaderFilter)
	if status, kind, message, matched := ApplyErrorPassthroughRule(c, platform, failure.Status, failure.Body, failure.Status, "upstream_error", "Upstream request failed"); matched {
		// Remove Content-Encoding because the rewritten JSON error is uncompressed.
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Writer.Header().Del("Content-Encoding")
		DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
		return
	}
	contentType := failure.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	c.Data(failure.Status, contentType, failure.Body)
}

// WriteDeepSeekToolsFailoverExhausted presents an exhausted DeepSeek tool
// failover error when no response has been written yet. It preserves
// Retry-After, applies administrator error passthrough rules, and records Ops
// upstream error metadata.
func WriteDeepSeekToolsFailoverExhausted(c *gin.Context, failure *forward.UpstreamFailoverError) {
	if c.Writer.Written() {
		return
	}
	CopyFailoverRetryAfter(c, http.Header(failure.ResponseHeaders))
	status, kind, message := http.StatusBadGateway, "upstream_error", "Upstream request failed"
	switch failure.StatusCode {
	case http.StatusUnauthorized:
		message = "Upstream authentication failed, please contact administrator"
	case http.StatusPaymentRequired:
		message = "Upstream provider balance is insufficient"
	case http.StatusForbidden:
		message = "Upstream access forbidden, please contact administrator"
	case http.StatusTooManyRequests:
		status, kind, message = http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later"
	case 500, 502, 503, 504:
		message = "Upstream service temporarily unavailable"
	}
	status, kind, message, _ = ApplyErrorPassthroughRule(c, failure.ProviderPlatform(provider.PlatformDeepseek), failure.StatusCode, failure.ResponseBody, status, kind, message)
	SetOpsUpstreamError(c, failure.StatusCode, upstream.ExtractErrorMessage(failure.ResponseBody), "")
	DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
}

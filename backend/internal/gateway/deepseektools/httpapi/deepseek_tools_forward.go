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
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_forward.go executes DeepSeek standalone Search, Fetch, OCR,
// TTS, and ASR exchanges and applies tool-specific error, health, and failover
// policies. Standalone tool requests have no model parameter and bypass model
// mapping and token-pricing preflight. Successful HTTP 200 responses are
// delivered directly to the client (JSON or audio/wav) with billable quantities
// computed from the response payload or validated TTS text length.
//
// Upstream HTTP failures follow DeepSeek's tool semantics: client validation
// and unsupported media format errors (400, 413, 415, 422) pass through without
// failover or health penalties, and target-site 403/404 responses pass through
// on Fetch while failing over on Search, OCR, TTS, and ASR. Status 402 triggers
// DeepSeek's balance cooldown and failover, while 429 and non-Fetch 404 fail
// over without applying global model cooldowns.

// Executor runs one standalone DeepSeek tool attempt.
type Executor struct {
	// Transport executes upstream HTTP requests for selected DeepSeek providers.
	// Forward fails locally with HTTP 503 when Transport is nil.
	Transport httpclient.UpstreamTransport
	// Profiles optionally resolves provider TLS fingerprint profiles before dispatch.
	Profiles *egressprovider.TLSProfiles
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
// standalone Search, Fetch, OCR, TTS, or ASR request, and classifies upstream
// failures for failover or client passthrough. Served responses return their
// billable quantities even if downstream writing fails so completion recording
// still runs.
//
// Non-200 upstream responses are classified by
// deepseek.ClassifyToolHTTPErrorForKind: client, media, and Fetch target-site
// errors pass through directly, provider faults update health before returning
// UpstreamFailoverError, and tool 429 or non-Fetch 404 responses fail over
// without applying global model cooldowns. Transport errors on active requests
// return a 502 UpstreamFailoverError.
func (s *Executor) Forward(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, kind deepseek.ToolKind, prepared deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
	var result deepseek.ToolResult
	if s == nil || s.Transport == nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusServiceUnavailable, "api_error", "DeepSeek tools execution is not configured")
		return result, errors.New("DeepSeek tools execution is not configured")
	}
	if target == nil || target.Record.Platform != capability.PlatformDeepseek || target.Record.Type != capability.ProviderTypeAPIKey {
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
	gatewayhttp.SetOpsUpstreamModel(c, logicalModel)
	gatewayhttp.SetActualUpstreamEndpoint(c, kind.EndpointPath())

	proxy := ""
	if selected.Record.ProxyID != nil && selected.Record.Proxy != nil {
		proxy = selected.Record.Proxy.URL()
	}
	var tlsProfile *tlsfingerprint.Profile
	if s.Profiles != nil {
		tlsProfile = s.Profiles.ResolveRequestTLS(egress.TLSSelection{
			Enabled:         selected.Record.IsTLSFingerprintEnabled(),
			DirectProfileID: selected.Record.GetTLSFingerprintProfileID(),
		})
	}
	toolTarget := &deepseek.ToolTarget{
		ProviderID:        selected.Record.ID,
		URL:               endpointURL,
		Token:             token,
		ContentType:       prepared.ContentType,
		Accept:            prepared.Accept,
		RequestedTTSChars: prepared.RequestedTTSChars,
		ReadLimit:         s.ReadLimit,
		Enter:             s.Enter,
		ApplyHeaders: func(h http.Header) {
			transport.ApplyExecutionHeadersWithModel(ctx, selected, logicalModel, h)
			transport.FinalizeRequestHeaders(selected, endpointURL, gatewayexchange.ClientHeaderReader(c), h)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			return s.Transport.DoWithTLS(req, proxy, selected.Record.ID, selected.Record.Concurrency, tlsProfile)
		},
		WriteHeaders: func(out, in http.Header) {
			egressprovider.WriteFilteredHeaders(out, in, s.HeaderFilter)
		},
	}

	result, err = (deepseek.ToolExecutor{}).Execute(ctx, kind, toolTarget, prepared.Body, gatewayhttp.NewResponseSink(c))
	// Ops stores whole milliseconds, discarding submillisecond attempt timing.
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, result.Duration.Milliseconds())
	if result.Served {
		return result, err
	}
	if failure, ok := errors.AsType[*deepseek.HTTPError](err); ok {
		gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
			RuleBody:           failure.Body,
			Platform:           selected.Record.Platform,
			ProviderID:         selected.Record.ID,
			ProviderName:       selected.Record.Name,
			UpstreamStatusCode: failure.Status,
			UpstreamRequestID:  failure.Header.Get("x-request-id"),
			Kind:               "upstream_error",
			Message:            failure.Error(),
		})
		decision := deepseek.ClassifyToolHTTPErrorForKind(kind, failure.Status)
		if !decision.Failover && !decision.RecordHealth {
			// Client validation, unsupported media format, and target-site Fetch errors
			// (400, 413, 415, 422, plus Fetch 403/404) pass through without failover.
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
			retryFailure := &failover.UpstreamFailoverError{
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
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusInternalServerError, "upstream_error", "Upstream request failed")
			return result, err
		}
		s.writeUpstreamError(c, selected.Record.Platform, failure)
		return result, err
	}
	// Active transport failures did not deliver output and can switch providers.
	if result.FailureClass == "transport" && ctx.Err() == nil {
		return result, &failover.UpstreamFailoverError{Platform: selected.Record.Platform, StatusCode: http.StatusBadGateway}
	}
	return result, err
}

// writeUpstreamError forwards a buffered DeepSeek tool error response after
// copying filtered headers and checking administrator passthrough rules. Already
// committed Gin writers return immediately without rewriting response bytes.
func (s *Executor) writeUpstreamError(c *gin.Context, platform string, failure *deepseek.HTTPError) {
	if c.Writer.Written() {
		return
	}
	egressprovider.WriteFilteredHeaders(c.Writer.Header(), failure.Header, s.HeaderFilter)
	if status, kind, message, matched := gatewayhttp.ApplyErrorPassthroughRule(c, platform, failure.Status, failure.Body, failure.Status, "upstream_error", "Upstream request failed"); matched {
		// Remove Content-Encoding because the rewritten JSON error is uncompressed.
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Writer.Header().Del("Content-Encoding")
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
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
func writeFailoverExhausted(c *gin.Context, failure *failover.UpstreamFailoverError) {
	if c.Writer.Written() {
		return
	}
	gatewayhttp.CopyFailoverRetryAfter(c, http.Header(failure.ResponseHeaders))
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
	status, kind, message, _ = gatewayhttp.ApplyErrorPassthroughRule(c, failure.ProviderPlatform(capability.PlatformDeepseek), failure.StatusCode, failure.ResponseBody, status, kind, message)
	gatewayhttp.SetOpsUpstreamError(c, failure.StatusCode, upstream.ExtractErrorMessage(failure.ResponseBody), "")
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
}

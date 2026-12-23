package exchange

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_images_execution.go executes the selected OpenAI image route.
// Both native Images and hosted Responses consume the same model plan.
// The transport retains separate delivery and recovery policies.
//
// Image exchanges are detached from client cancellation so completed image
// and token evidence can survive a disconnected downstream. Native execution
// owns response-body cleanup and activity release; the HTTP adapter owns
// failure policy and response presentation. Successful eligible transports
// can use requested image count when no positive output count was observed,
// while failed native retention requires positive completed-image evidence. URL
// backfill occurs after response usage and dimensions are observed, keeping
// downloaded delivery bytes from redefining those measurements.
// Streaming attempts share the HTTP SSE controller through header waits and
// buffered JSON reads; response writers take over after those heartbeats stop.

const (
	// openAIImagesGenerationsURL and openAIImagesEditsURL identify default Images
	// operations; OpenAIRequests.ImagesURL can instead use the configured provider base.
	openAIImagesGenerationsURL = "https://api.openai.com/v1/images/generations"
	openAIImagesEditsURL       = "https://api.openai.com/v1/images/edits"
)

// OpenAIImagesExecutor binds one selected image exchange with HTTP output and
// failure policy.
type OpenAIImagesExecutor struct {
	Requests *OpenAIRequests       // shared credentials and request transport
	Output   *OpenAIResponseOutput // bound image readers and HTTP policy
	// Cooldown optionally writes confirmed image-tool unavailability. A nil
	// cooldown service is accepted by Apply and leaves provider state unchanged.
	Cooldown *provideradapter.ImageToolCooldown
	// Enter optionally tracks this exchange in application activity. Accepted
	// cleanup runs after native response-body handling, including HTTP error replay.
	Enter func() (func(), error)
}

// ForwardImages rechecks the hydrated provider once and carries the resolved
// plan through credential recovery without remapping an alias.
func (s *OpenAIImagesExecutor) ForwardImages(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	parsed *upstream.ImageRequest,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	if parsed == nil {
		return nil, fmt.Errorf("parsed images request is required")
	}
	target, err := gatewayprovider.ProviderForProtocolAttempt(ctx, provider)
	if err != nil {
		return nil, err
	}
	var attrs *routing.ModelAttributeService
	if s.Requests != nil && s.Requests.Readers != nil {
		attrs = s.Requests.Readers.Attributes
	}
	route, err := gatewayprovider.ResolveImageCapabilities(ctx, target, attrs)
	if err != nil {
		return nil, err
	}
	if route.UpstreamProtocol == protocol.ProtocolOpenAIResponses {
		return s.forwardOpenAIImagesOAuth(ctx, c, target, parsed, route, tlsRouterMatch...)
	}
	if route.UpstreamProtocol != parsed.Protocol() {
		return nil, fmt.Errorf("unexpected Images route %s", route.UpstreamProtocol)
	}
	return s.forwardOpenAIImagesAPIKey(ctx, c, target, body, parsed, route, tlsRouterMatch...)
}

// forwardOpenAIImagesAPIKey executes native Images with the selected
// model and endpoint mode, preserving the original request format.
//
// Detachment removes client cancellation and deadlines before credential
// resolution and exchange while retaining any server-abort signal. Its returned
// release hook is a no-op. Native execution closes the response body before
// releasing activity. HTTP rejection uses health and failover policy or final image
// error presentation. Other outcomes retain image count through ImageOutcome,
// including requested-count substitution on its eligible successful paths and
// positive native completed-image evidence after an error.
func (s *OpenAIImagesExecutor) forwardOpenAIImagesAPIKey(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	parsed *upstream.ImageRequest,
	route routing.CandidatePlan,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*gatewayexecution.Observation, error) {
	startTime := time.Now()
	requestModel, upstreamModel := route.Models.GroupMappedModel, route.Models.ProviderMappedModel
	gatewayhttp.SetOpsUpstreamModel(c, upstreamModel)
	logging.LegacyPrintf(
		"service.openai_gateway",
		"[OpenAI] Images request routing request_model=%s upstream_model=%s endpoint=%s provider_type=%s",
		strings.TrimSpace(parsed.Model),
		upstreamModel,
		parsed.Endpoint,
		provider.Record.Type,
	)
	protocolID := route.UpstreamProtocol
	mode, err := gatewayprovider.ExecutionProtocolRecord(provider).ImageStreamMode(protocolID)
	if err != nil {
		return nil, err
	}
	forwardBody, forwardContentType, err := upstream.RewriteImageRequest(body, parsed.ContentType, upstreamModel, mode, parsed.Stream)
	if err != nil {
		return nil, err
	}
	if parsed.Image.OutputFormat == "gif" {
		forwardBody, forwardContentType, err = upstream.RewriteImageGIFOptions(forwardBody, forwardContentType, *parsed.Image.FrameCount, *parsed.Image.FrameDurationMS)
		if err != nil {
			return nil, err
		}
	}
	// Continue the selected exchange after client departure so an image and its
	// observed tokens can still reach completion. A retained server-abort signal can
	// stop this work; header waits also use the transport's configured budget.
	ctx = transport.WithClientModelIfAbsent(ctx, requestModel)
	upstreamCtx, releaseUpstreamCtx := transport.DetachUpstreamContext(ctx)
	defer releaseUpstreamCtx()

	token, _, err := s.Requests.Credentials.Resolve(upstreamCtx, gatewayprovider.ExecutionRecord(provider))
	if err != nil {
		return nil, err
	}
	upstreamReq, err := s.buildOpenAIImagesRequest(upstreamCtx, c, provider, forwardBody, forwardContentType, token, parsed.Endpoint, upstreamModel, tlsRouterMatch...)
	if err != nil {
		return nil, err
	}

	// Request headers describe the selected upstream representation, independently
	// of the client-facing response mode retained by the original parsed request.
	if mode.UpstreamStream(parsed.Stream) {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}
	proxyURL := ""
	if provider.Record.ProxyID != nil && provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}

	options := s.Output.ImageOptions(c)
	options.ExpectedGIF = parsed.Image.OutputFormat == "gif"
	options.ExpectedImages = parsed.Image.N
	download := s.imageBackfillOptions(provider, parsed.Request)
	options.FetchImage = func(rawURL string) (string, error) {
		// URL expansion can outlast an ingress idle timeout. This download owns
		// output waiting exclusively; stop its heartbeat before event delivery resumes.
		if parsed.Stream && options.StartKeepalive != nil {
			stop := options.StartKeepalive()
			defer stop()
		}
		return download.FetchBase64(upstreamCtx, rawURL)
	}
	// Native nonstream reading extracts usage and dimensions before invoking this
	// delivery conversion, so downloaded image bytes cannot replace the observed billing data.
	options.Backfill = func(doc *images.Document) []byte {
		return download.Backfill(upstreamCtx, doc)
	}
	var legacyHTTPResult *gatewayexecution.Observation
	httpFailure := false
	target := &upstreamopenai.ImagesTarget{
		ProviderID: provider.Record.ID,
		OAuth:      false,
		Model:      upstreamModel,
		StartedAt:  startTime,

		Request: upstreamReq,
		Options: options,
		Enter:   s.Enter,

		ResponseFormat: parsed.Image.ResponseFormat,
		StreamPrefix:   upstreamopenai.OpenAIImagesStreamPrefix(parsed),

		Do: func(req *http.Request) (*http.Response, error) {
			upstreamStart := time.Now()
			resp, err := s.Requests.Transport.DoWithTLS(req, proxyURL, provider.Record.ID, provider.Record.Concurrency, s.Requests.TLSProfile(provider, tlsRouterMatch...))
			// Ops upstream timing uses whole milliseconds measured around this exchange.
			gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
			if resp != nil {
				options.Logf("[OpenAI] Images mode provider_id=%d client_stream=%t upstream_stream=%t response_stream=%t conversion=%t", provider.Record.ID, parsed.Stream, mode.UpstreamStream(parsed.Stream), upstreamopenai.IsEventStreamResponse(resp.Header), parsed.Stream != upstreamopenai.IsEventStreamResponse(resp.Header))
			}
			return resp, err
		},

		TransportError: func(err error) error {
			// Return client cancellation unwrapped so outer image handling recognizes
			// disconnection instead of recording an upstream request error or 502.
			if errors.Is(err, context.Canceled) {
				return err
			}
			safeErr := logredact.SanitizeUpstreamQueries(err.Error())
			gatewayhttp.SetOpsUpstreamError(c, 0, safeErr, "")
			gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				Platform:           provider.Record.Platform,
				ProviderID:         provider.Record.ID,
				ProviderName:       provider.Record.Name,
				UpstreamStatusCode: 0,
				UpstreamURL:        logredact.SafeUpstreamURL(upstreamReq.URL.String()),
				Kind:               "request_error",
				Message:            safeErr,
			})
			return fmt.Errorf("upstream request failed: %s", safeErr)
		},

		ReadErrorBody: s.Output.ReadErrorBody,

		RedactErrorBody: func(body []byte) []byte { return s.Requests.Identity.Redact(upstreamCtx, provider, body) },

		HTTPError: func(resp *http.Response, respBody []byte) error {
			// Native execution has closed the acquired body and installed redacted replay
			// bytes. Preserve this HTTP failure path separately from successful image counting.
			httpFailure = true
			upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(respBody)))
			shouldDisable := false
			// Apply policy only after HTTP failure qualifies for failover. Keep
			// access-state errors typed so the outer media attempt can select recovery
			// from the rejection rather than count it as image output.
			_, err := gatewaygeneration.ResolveImageFailure(gatewaygeneration.ImageFailurePorts{
				Failover: func() bool {
					return health.ShouldFailoverOpenAIResponse(resp.StatusCode, upstreamMsg, respBody)
				},
				Observe: func() {
					gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
						RuleBody: respBody,
						Platform: provider.Record.Platform,

						ProviderID: provider.Record.ID,

						ProviderName: provider.Record.Name,

						UpstreamStatusCode: resp.StatusCode,

						UpstreamRequestID: resp.Header.Get("x-request-id"),

						UpstreamURL: logredact.SafeUpstreamURL(upstreamReq.URL.String()),

						Kind: "failover",

						Message: upstreamMsg,
					}, telemetry.RequestAttemptFromResponse(resp))
				},
				ApplyPolicy: func() bool {
					shouldDisable = s.Output.ApplyHTTPFailure(upstreamCtx, resp, provider, respBody, upstreamModel).StopScheduling
					return false
				},
				NewFailover: func() error {
					retryableOnSameProvider := !shouldDisable && provider.View().IsPoolMode() && provider.View().IsPoolModeRetryableStatus(resp.StatusCode)
					if provider.View().IsOpenAIOAuthLike() && resp.StatusCode == http.StatusTooManyRequests {
						return (health.OpenAIFailoverPolicy{Health: s.Output.Health}).NewProviderFailure(provider, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameProvider)
					}
					if health.IsOpenAIHTTPUpstreamAccessStateError(resp.StatusCode, upstreamMsg, respBody) {
						return health.NewOpenAIUpstreamFailure(provider, resp.StatusCode, resp.Header, respBody, upstreamMsg, retryableOnSameProvider)
					}
					return &failover.UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody, RetryableOnSameProvider: retryableOnSameProvider}
				},
				Handle: func() error {
					var failure error
					legacyHTTPResult, failure = s.handleOpenAIImagesErrorResponse(upstreamCtx, resp, c, provider, forwardBody, upstreamModel)
					return failure
				},
			})
			return err
		},
	}
	result, err := (upstreamopenai.ImagesExecutor{}).Execute(upstreamCtx, upstream.AttemptInput{Protocol: protocolID, ResponseModel: requestModel, Stream: parsed.Stream, Target: target}, gatewayhttp.ResponseSink{Writer: c.Writer})
	if httpFailure {
		return legacyHTTPResult, err
	}
	// Requested-count substitution belongs to eligible successful transport paths.
	// Failed attempts need positive streamed image evidence before retaining a result.
	imageCount, retain := gatewayimage.ImageOutcome(parsed.Stream, false, upstreamopenai.IsEventStreamResponse(result.UpstreamHeaders), parsed.Image.N, result.ObservedImages, err)
	if !retain {
		return nil, err
	}
	return capture.ImagesForwardResult(result, parsed, imageCount), err
}

// buildOpenAIImagesRequest creates an authenticated Images POST for the
// selected endpoint and provider base URL. Invalid target resolution returns
// before request construction. Native building applies allowed client
// headers, User-Agent and enabled provider overrides while retaining the
// supplied body content type.
func (s *OpenAIImagesExecutor) buildOpenAIImagesRequest(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	body []byte,
	contentType string,
	token string,
	endpoint string,
	upstreamModel string,
	tlsRouterMatch ...egress.TLSFingerprintRouterMatchResult,
) (*http.Request, error) {
	targetURL, err := s.Requests.ImagesURL(provider, endpoint)
	if err != nil {
		return nil, err
	}

	options := s.Requests.responseOptions(ctx, c, provider, token, targetURL, upstreamModel, false, "http", tlsRouterMatch...)
	options.AllowHeader = AllowOpenAIPassthroughHeader
	return upstreamopenai.BuildImagesRequest(ctx, body, contentType, options)
}

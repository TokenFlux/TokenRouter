package exchange

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaygrok "github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewayvideo "github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// grok_media_execution.go executes Grok image and video requests and captures
// their observed media usage for completion.
// Grok image results and asynchronous video tasks produce different billing
// inputs. Image execution counts actual returned outputs; video creation
// retains the task ID and request pricing parameters with a zero video count.
// Status or content observation can later report a completed video while
// preserving its saved creation metadata.
//
// Body preparation precedes provider model mapping and capability resolution,
// and the original parsed request remains available for media dimensions.
// Video downloads first read task status, then acquire a content resource
// whose close ends the platform activity. Health classification occurs before
// final client error rules, and empty successful image output becomes a
// failover signal before normal response delivery.

// grokMediaUsageMetadata holds endpoint-specific observations used to build
// completion results.
type grokMediaUsageMetadata struct {
	ImageOperation     string              // Image endpoint choice.
	ServedImageQuality string              // Explicit quality reported by the service.
	ResponseID         string              // upstream video task identity
	Usage              openai.ForwardUsage // observed token usage
	// Model and BillingModel are filled by accepted video-status billing data.
	// Nonempty values replace the request-derived identities in ForwardGrokMedia's
	// status result; other endpoints retain their request identities.
	Model            string   // status-observed result model
	BillingModel     string   // status-resolved billing model
	ImageCount       int      // returned image output count
	ImageFrameCount  int      // encoded output frame billing units
	ImageSize        string   // image billing size tier
	ImageInputSize   string   // requested image dimensions
	ImageOutputSizes []string // observed output image sizes
	// VideoCount stays zero for task creation and becomes positive only when
	// a status response supplies completed-video billing evidence to this adapter.
	VideoCount           int
	VideoResolution      string // video billing resolution
	VideoDurationSeconds int    // video duration seconds
	VideoState           string // observed video task state
}

// ExtractGrokVideoBillingFromStatusBody delegates completed-video extraction
// and returns its billing result, or nil when completion evidence is absent.
// Status model and duration take precedence when supplied; saved creation data
// provides resolution and missing billing identities.
func ExtractGrokVideoBillingFromStatusBody(statusBody []byte, pending *gatewayvideo.GrokVideoPendingBilling, requestID string) *gatewayexecution.Observation {
	value := gatewayvideo.ExtractGrokVideoBillingFromStatusBody(statusBody, pending, requestID, extractGrokMediaVideoRequestID(statusBody))
	if value == nil {
		return nil
	}
	return &gatewayexecution.Observation{ResponseID: value.ResponseID, ModelIdentity: gatewayexecution.ModelIdentity{Model: value.Model, BillingModel: value.BillingModel, UpstreamModel: value.UpstreamModel}, VideoResult: gatewayexecution.VideoResult{VideoCount: value.VideoCount, VideoResolution: value.VideoResolution, VideoDurationSeconds: value.VideoDurationSeconds}}
}

// ForwardGrokMedia executes image or video submission or status and returns
// observations for request completion. The provider is required and must be
// Grok; video-content endpoints take their dedicated status-and-download path.
// Other requests are prepared, normalized and mapped before transport, with
// capability resolution applied to body-bearing requests.
//
// The original parsed model and media dimensions stay available beside
// provider-mapped billing and upstream identities. Images require actual
// output before client delivery; video creation saves task parameters with
// zero billable video count, while status observations can supply completed
// units. Provider health precedes error presentation, and the delegated
// platform executor owns response cleanup for this synchronous attempt.
func (s *GrokExecutor) ForwardGrokMedia(
	ctx context.Context,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	endpoint grok.GrokMediaEndpoint,
	requestID string,
	parsed *upstream.ImageRequest,
	body []byte,
	contentType string,
) (*gatewayexecution.Observation, error) {
	startTime := time.Now()
	if provider == nil {
		return nil, fmt.Errorf("grok provider is required")
	}
	if provider.Record.Platform != capability.PlatformGrok {
		return nil, fmt.Errorf("provider platform %s is not supported for grok media", provider.Record.Platform)
	}

	var route routing.CandidatePlan
	if endpoint == grok.GrokMediaEndpointImagesGenerations || endpoint == grok.GrokMediaEndpointImagesEdits {
		if parsed == nil {
			return nil, errors.New("missing parsed image request")
		}
		selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, provider)
		if err != nil {
			return nil, err
		}
		provider = selected
		route, err = gatewayprovider.ResolveImageCapabilities(ctx, provider, s.Attributes)
		if err != nil {
			return nil, err
		}
		if route.UpstreamProtocol != parsed.Protocol() {
			return nil, errors.New("unexpected xAI image route")
		}
		// Native requests keep their quality on the wire. Reject unsupported
		// choices before an upstream can return an image with no price cell.
		media := provider.Capabilities.Attributes.Media
		quality := strings.ToLower(strings.TrimSpace(parsed.Image.Quality))
		if quality != "" && quality != "auto" && media != nil && media.Qualities != nil && !slices.Contains(media.Qualities, quality) {
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected image model does not support this quality")
		}
	}
	token, _, err := s.Credentials.Resolve(ctx, gatewayhttp.RequestCredentialBudget(c), gatewayhttp.CredentialObserver{Context: c}, provider)
	if err != nil {
		return nil, err
	}
	if endpoint == grok.GrokMediaEndpointVideoContent {
		return nil, errors.New("video downloads require bound content access")
	}
	targetURL, err := s.Routes.Media(provider, endpoint, requestID)
	if err != nil {
		return nil, err
	}

	// The public multipart reader owns all uploaded bytes. Only native
	// JSON needs xAI's legacy field normalization and video metadata parser.
	codec := gatewaygrok.GrokMediaCodec()
	binaryEdit := parsed != nil && parsed.Multipart && parsed.IsEdits()
	var requestInfo grok.GrokMediaRequestInfo
	var references int
	if binaryEdit {
		requestInfo.Model = parsed.Model
		requestInfo.Size = parsed.Image.Size
		requestInfo.Quality = parsed.Image.Quality
		requestInfo.ImageResolution = codec.GrokImagineImageResolutionFromSize(parsed.Image.Size)
		references = parsed.ImageIntent().References
	} else {
		body, contentType, err = codec.NormalizeGrokMediaForwardBody(endpoint, body, contentType)
		if err != nil {
			return nil, err
		}
		// Read the final resolution after adapting geometry. The original size
		// is client evidence only and may not be an available xAI rate.
		body, contentType, err = codec.SanitizeGrokMediaForwardBody(endpoint, body, contentType)
		if err != nil {
			return nil, err
		}
		requestInfo = codec.ParseGrokMediaRequest(contentType, body)
		references = len(requestInfo.InputImageURLs) + len(requestInfo.Uploads)
	}
	billingModel := requestInfo.Model
	upstreamModel := billingModel
	if endpoint.RequiresRequestBody() {
		if route.Operation.IsImage() {
			billingModel = route.Models.ProviderMappedModel
			upstreamModel = billingModel
		} else {
			policy := gatewayprovider.ExecutionModelPolicy(provider)
			if mapped := strings.TrimSpace(policy.Mapped(requestInfo.Model)); mapped != "" {
				billingModel = mapped
			}
			upstreamModel = policy.NormalizeOpenAI(billingModel)
			resolved, err := gatewayprovider.ResolveModelAttributes(ctx, provider, upstreamModel, s.Attributes)
			if err != nil {
				return nil, err
			}
			provider.Capabilities = &resolved
		}
		if binaryEdit {
			req := *parsed.Request
			req.Model = upstreamModel
			req.Image = parsed.Image.Clone()
			req.Image.Size = requestInfo.ImageResolution
			if req.Image.AspectRatio == "" {
				req.Image.AspectRatio = codec.GrokImagineAspectRatioFromSize(requestInfo.Size)
			}
			body, contentType, _, err = convert.EncodeImageRequest(&req, convert.Route{Client: route.ClientProtocol, Upstream: route.UpstreamProtocol, Dialect: ir.Dialect{Image: ir.ImageDialect{Grok: true}}})
			if err != nil {
				return nil, err
			}
		} else if upstreamModel != requestInfo.Model {
			body, contentType, err = upstream.RewriteImageModel(body, contentType, upstreamModel)
			if err != nil {
				return nil, fmt.Errorf("rewrite grok media provider mapped model: %w", err)
			}
		}
		modeltrace.RegisterStage(ctx, upstreamModel)
	}

	// Retain request values and server-abort state while detaching client deadlines,
	// giving this platform exchange the same context policy as Grok text and Voice.
	ctx = transport.WithClientModelIfAbsent(ctx, requestInfo.Model)
	upstreamCtx, releaseUpstreamCtx := transport.DetachUpstreamContext(ctx)
	defer releaseUpstreamCtx()
	var cliHeaders func(http.Header)
	if provider.View().IsGrokOAuth() && isGrokCLIProxyTarget(targetURL) {
		cliHeaders = grok.ApplyCLIHeaders
	}
	req, err := grok.BuildMediaRequest(upstreamCtx, endpoint, targetURL, token, contentType, body, cliHeaders, transport.BindExecutionHeadersWithModel(upstreamCtx, provider, upstreamModel))
	if err != nil {
		return nil, err
	}
	writeResource := endpoint.IsGenerationRequest() && !route.Operation.IsImage()
	if writeResource {
		req = grok.ProtectResourceWrite(req)
	}
	proxyURL := ""
	if provider.Record.ProxyID != nil && provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}
	handled := false
	var handledResult *gatewayexecution.Observation
	target := &grok.MediaTarget{
		ProviderID: provider.Record.ID,
		Endpoint:   endpoint,
		Request:    req,
		StartedAt:  startTime,
		Enter:      s.Enter,
		Do: func(req *http.Request) (*http.Response, error) {
			return s.Transport.Do(req, proxyURL, provider.Record.ID, provider.Record.Concurrency)
		},
		AfterExchange: func(elapsed time.Duration, err error) error {
			// Ops stores whole milliseconds, discarding submillisecond exchange timing.
			gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, elapsed.Milliseconds())
			return s.Failure.handleResourceExchange(ctx, c, provider, err, writeResource)
		},
		BeforeResponse: func(resp *http.Response) (bool, error) {
			if writeResource {
				if err := ambiguousWriteResponse(c, provider, resp.StatusCode); err != nil {
					return true, err
				}
			}
			if resp.StatusCode >= 400 {
				handled = true
				var err error
				handledResult, err = s.handleGrokMediaErrorResponse(ctx, resp, c, provider, requeststate.FirstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("xai-request-id")), upstreamModel)
				return true, err
			}
			s.Health.ObserveResponse(ctx, provider.View(), resp.Header, resp.StatusCode, requestInfo.Model)
			return false, nil
		},
		ReadBody: func(reader io.Reader) ([]byte, error) {
			return s.readGrokResponse(ctx, c, provider, writeResource, reader, func(data []byte) bool { return extractGrokMediaVideoRequestID(data) != "" })
		},

		TransformBody: func(data []byte) []byte {
			if endpoint == grok.GrokMediaEndpointVideoStatus {
				return rewriteGrokMediaVideoContentURLs(data, requestID, gatewayhttp.GrokMediaContentProxyURL(c, requestID))
			}
			return data
		},
		CopyHeaders: func(dst, src http.Header) {
			WriteOpenAIPassthroughResponseHeaders(dst, src, s.Output.Headers)
		},
	}
	var meta grokMediaUsageMetadata
	if route.Operation.IsImage() {
		target.ConsumeImage = func(doc *images.Document) error {
			meta.ImageCount = len(doc.Items)
			meta.Usage = doc.Usage
			meta.ImageOperation = "generate"
			if endpoint == grok.GrokMediaEndpointImagesEdits {
				meta.ImageOperation = "edit"
			}
			meta.ServedImageQuality = grok.ServedImageQuality(doc.Body)
			meta.ImageSize = grok.ImageBillingResolution(requestInfo.ImageResolution)
			meta.ImageInputSize = parsed.Image.Size
			meta.ImageOutputSizes = doc.Sizes
			return upstream.RequireImageCount(parsed.Image.N, meta.ImageCount)
		}
		target.ImageResponse = upstream.NewImageResponse(s.Output.Options.ImageLimits)
	}
	var sink upstream.OutputSink
	if c != nil {
		sink = gatewayhttp.ResponseSink{Writer: c.Writer}
	}
	result, err := (grok.MediaExecutor{}).Execute(upstreamCtx, upstream.AttemptInput{Protocol: gatewaygrok.GrokMediaPlan(endpoint).UpstreamProtocol, Body: body, ResponseModel: requestInfo.Model, Target: target}, sink)
	if handled {
		return handledResult, err
	}
	if failure, ok := errors.AsType[*upstream.ImageFailure](err); ok {
		gatewayhttp.SetOpsUpstreamError(c, target.ImageResponse.HTTPStatus, failure.Message, target.ImageResponse.Detail(failure.Stage))
		report := upstreamopenai.ImageFailureResponse(failure)
		WriteOpenAIImagesUpstreamErrorResponse(c, report)
		if !errors.Is(failure, upstream.ErrIncompleteImageCount) {
			return nil, report
		}
		// The partial receipt still travels through completion, without retry.
		err = report
	} else if err != nil {
		// An empty HTTP success has supplied no image units or client body; retain
		// its response evidence as failover data so another provider can satisfy generation.
		if missing, ok := errors.AsType[*grok.MissingImageOutput](err); ok {
			gatewayhttp.SetOpsUpstreamError(c, http.StatusBadGateway, missing.Error(), logredact.TruncateUTF8(string(missing.Body), 512))
			return nil, &failover.UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: missing.Body, ResponseHeaders: missing.Headers}
		}
		return nil, err
	}
	if target.ImageResponse == nil {
		meta = grokVideoUsageFromResponse(endpoint, requestInfo, result.MediaBody)
	}
	usage := meta
	resultModel := requestInfo.Model
	resultBillingModel := billingModel
	if endpoint == grok.GrokMediaEndpointVideoStatus {
		// Status queries have no request-body model; billable status data supplies the result models.
		if m := strings.TrimSpace(usage.Model); m != "" {
			resultModel = m
		}
		if m := strings.TrimSpace(usage.BillingModel); m != "" {
			resultBillingModel = m
		}
	}
	return &gatewayexecution.Observation{
		RequestAttempt:  result.RequestAttempt,
		RequestID:       result.RequestID,
		UpstreamHeaders: result.UpstreamHeaders,
		ResponseID:      usage.ResponseID,
		Usage:           usage.Usage,
		ModelIdentity:   gatewayexecution.ModelIdentity{Model: resultModel, BillingModel: resultBillingModel, UpstreamModel: upstreamModel},
		ResponseHeaders: result.UpstreamHeaders.Clone(),
		Duration:        time.Since(startTime),
		ImageResult:     gatewayexecution.ImageResult{ImageCount: usage.ImageCount, ImageOperation: usage.ImageOperation, ImageQuality: requestInfo.Quality, ServedImageQuality: usage.ServedImageQuality, ImageInputCount: references, ImageFrameCount: usage.ImageFrameCount, ImageSize: usage.ImageSize, FixedImageTier: usage.ImageSize, ImageInputSize: usage.ImageInputSize, ImageOutputSizes: usage.ImageOutputSizes},
		VideoResult:     gatewayexecution.VideoResult{VideoCount: usage.VideoCount, VideoState: usage.VideoState, VideoResolution: usage.VideoResolution, VideoDurationSeconds: usage.VideoDurationSeconds},
	}, err
}

// ForwardVideoContent publishes the validated task receipt before opening the
// download. A later error retains the receipt while delivery diagnostics belong
// to the download exchange. No media bytes are retained for settlement.
func (s *GrokExecutor) ForwardVideoContent(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, requestID string, observe func(*gatewayexecution.Observation)) (result *gatewayexecution.Observation, failure error) {
	startTime := time.Now()
	if provider == nil || provider.Record.Platform != capability.PlatformGrok || strings.TrimSpace(requestID) == "" {
		return nil, errors.New("missing Grok video owner")
	}
	token, _, err := s.Credentials.Resolve(ctx, gatewayhttp.RequestCredentialBudget(c), gatewayhttp.CredentialObserver{Context: c}, provider)
	if err != nil {
		return nil, err
	}
	statusURL, err := s.Routes.Media(provider, grok.GrokMediaEndpointVideoStatus, requestID)
	if err != nil {
		return nil, err
	}

	// Retain request values and server-abort state while detaching client deadlines,
	// giving this platform exchange the same context policy as Grok text and Voice.
	upstreamCtx, releaseUpstreamCtx := transport.DetachUpstreamContext(ctx)
	defer releaseUpstreamCtx()
	proxyURL := ""
	if provider.Record.ProxyID != nil && provider.Record.Proxy != nil {
		proxyURL = provider.Record.Proxy.URL()
	}
	rangeHeader := ""
	if c != nil {
		rangeHeader = c.GetHeader("Range")
	}
	handled := false
	var handledResult *gatewayexecution.Observation
	var dispatch telemetry.RequestAttemptRef
	defer func() { telemetry.ObserveRequestResult(ctx, dispatch, failure) }()
	resource, err := grok.OpenVideoContent(upstreamCtx, grok.VideoContentOptions{
		ObserveStatus: func(body []byte, headers http.Header, statusID string) {
			receipt := ExtractGrokVideoBillingFromStatusBody(body, nil, requestID)
			if receipt == nil {
				receipt = &gatewayexecution.Observation{}
			}
			receipt.VideoState = gatewayvideo.GrokVideoRequestState(body)
			receipt.RequestAttempt = dispatch
			receipt.UpstreamHeaders = headers
			receipt.RequestID = statusID
			receipt.Duration = time.Since(startTime)
			result = receipt
			if observe != nil {
				observe(receipt)
			}
		},
		StatusURL: statusURL,
		RequestID: requestID,
		Token:     token,
		Range:     rangeHeader,
		Context:   upstream.WithHTTPUpstreamRedirectsDisabled,
		ContentURL: func() (string, error) {
			return s.Routes.Media(provider, grok.GrokMediaEndpointVideoContent, requestID)
		},
		ApplyHeaders: func(headers http.Header, target string) {
			if provider.View().IsGrokOAuth() && isGrokCLIProxyTarget(target) {
				grok.ApplyCLIHeaders(headers)
			}
			transport.ApplyExecutionHeaders(upstreamCtx, provider, headers)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			// A second exchange starts only after status reading and URL validation
			// succeed. Finish that status dispatch before observing the content response.
			telemetry.ObserveRequestResult(ctx, dispatch, nil)
			resp, err := s.Transport.Do(req, proxyURL, provider.Record.ID, provider.Record.Concurrency)
			dispatch = telemetry.RequestAttemptFromResponse(resp)
			return resp, err
		},
		ReadStatus: func(reader io.Reader) ([]byte, error) {
			return gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
		},
		Latency: func(elapsed time.Duration) {
			// Ops stores whole milliseconds, discarding submillisecond exchange timing.
			gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsUpstreamLatencyMsKey, elapsed.Milliseconds())
		},
		TransportError: func(err error) error { return s.Failure.Handle(ctx, c, provider, err, false) },
		HTTPError: func(resp *http.Response, id string) error {
			handled = true
			var err error
			handledResult, err = s.handleGrokMediaErrorResponse(ctx, resp, c, provider, id, "")
			return err
		},
		Enter: s.Enter,
	})
	if handled && result == nil {
		return handledResult, err
	}
	if err != nil || resource == nil {
		return result, err
	}
	defer func() { _ = resource.Close() }()
	contentResp := &http.Response{StatusCode: resource.StatusCode, ContentLength: resource.ContentLength, Header: resource.Headers, Body: resource}
	s.Health.ObserveResponse(ctx, provider.View(), contentResp.Header, contentResp.StatusCode, "")
	// Keep the status snapshot immutable, including its dispatch and headers.
	delivered := *result
	delivered.RequestAttempt = dispatch
	delivered.RequestID = resource.RequestID
	delivered.UpstreamHeaders = contentResp.Header
	delivered.ResponseHeaders = contentResp.Header.Clone()
	err = gatewayhttp.WriteGrokMediaContentResponse(c, contentResp, func() { gatewayhttp.MarkResponseCommitted(c) })
	delivered.Duration = time.Since(startTime)
	return &delivered, err
}

// isGrokCLIProxyTarget reports whether the URL uses the Grok CLI proxy target.
func isGrokCLIProxyTarget(rawURL string) bool {
	return gatewaygrok.GrokMediaCodec().IsGrokCLIProxyTarget(rawURL)
}

// grokVideoUsageFromResponse combines token observations with endpoint-specific
// video billing metadata. Video creation retains task identity, resolution and
// duration with no completed-video count.
//
// Status endpoints separately preserve terminal-state observations and invoke
// completed-video extraction. Only accepted completion evidence fills result
// models, billable count and duration; other states still reach task
// bookkeeping with zero video units. Missing token usage remains its zero
// observation while media-specific evidence supplies the applicable pricing
// dimensions.
func grokVideoUsageFromResponse(endpoint grok.GrokMediaEndpoint, requestInfo grok.GrokMediaRequestInfo, responseBody []byte) grokMediaUsageMetadata {
	// Missing token usage leaves zero counters; the availability flag is discarded
	// because image and video completion can still use their independently observed units.
	usage, _ := openai.ExtractOpenAIUsageFromJSONBytes(responseBody)
	meta := grokMediaUsageMetadata{Usage: usage}
	switch endpoint {
	case grok.GrokMediaEndpointVideosGenerations, grok.GrokMediaEndpointVideosEdits, grok.GrokMediaEndpointVideosExtensions:
		// Creation accepts asynchronous work. Retain task identity and pricing
		// parameters while leaving the video count zero until status confirms completion.
		meta.ResponseID = extractGrokMediaVideoRequestID(responseBody)
		meta.VideoResolution = requestInfo.Resolution
		meta.VideoDurationSeconds = requestInfo.DurationSeconds
	case grok.GrokMediaEndpointVideoStatus:
		meta.VideoState = gatewayvideo.GrokVideoRequestState(responseBody)
		// Terminal state still reaches task bookkeeping, but billing units require
		// the extraction helper's done status and nonempty video URL evidence.
		if billed := ExtractGrokVideoBillingFromStatusBody(responseBody, nil, ""); billed != nil {
			meta.ResponseID = billed.ResponseID
			meta.Model = billed.Model
			meta.BillingModel = billed.BillingModel
			meta.VideoCount = billed.VideoCount
			meta.VideoResolution = billed.VideoResolution
			meta.VideoDurationSeconds = billed.VideoDurationSeconds
		}
	}
	return meta
}

// extractGrokMediaVideoRequestID delegates extraction of supported upstream
// video task identifiers.
func extractGrokMediaVideoRequestID(body []byte) string {
	return gatewaygrok.GrokMediaCodec().ExtractGrokMediaVideoRequestID(body)
}

// handleGrokMediaErrorResponse applies provider health, records sanitized
// diagnostics and delegates media failure selection. The response and provider
// are required; classification controls retry metadata before final
// administrator rules can rewrite client presentation.
func (s *GrokExecutor) handleGrokMediaErrorResponse(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	requestIDHeader string,
	requestedModel string,
) (*gatewayexecution.Observation, error) {
	body := s.Output.ReadErrorBody(resp)
	// Apply health policy before final client rules so rewritten presentation cannot
	// alter the pool observation, cooldown or retry decision derived from this response.
	decision := health.ApplyGrokExecutionHealth(ctx, s.Health, provider, resp.StatusCode, resp.Header, body, "", requestedModel)
	upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(body)))
	if upstreamMsg == "" {
		upstreamMsg = fmt.Sprintf("xAI upstream returned status %d", resp.StatusCode)
	}

	upstreamDetail := ""
	if s.Output.Options.LogUpstreamErrorBody {
		maxBytes := s.Output.Options.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		// Bound diagnostic retention while the full response body still determines
		// health classification, client-rule matching and returned failover evidence.
		upstreamDetail = logredact.TruncateUTF8(string(body), maxBytes)
	}
	gatewayhttp.SetOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
	return nil, gatewaygeneration.ResolveGrokFailure(resp.StatusCode, upstreamMsg, gatewaygeneration.GrokFailurePorts{
		ContentRejection: func() (bool, string) {
			if !grok.IsGrokContentPolicyRejection(resp.StatusCode, body) {
				return false, ""
			}
			return true, health.GrokContentPolicyClientMessage(body)
		},
		Generic: decision.ShouldReturnGenericError,
		Failover: func() *failover.UpstreamFailoverError {
			failure := health.GrokFailure(provider, resp.StatusCode, resp.Header, body, decision)
			return failure
		},
		Observe: func(kind, message string) {
			gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
				RuleBody:           body,
				Platform:           provider.Record.Platform,
				ProviderID:         provider.Record.ID,
				ProviderName:       provider.Record.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  requestIDHeader,
				Kind:               kind,
				Message:            message,
				Detail:             upstreamDetail,
			}, telemetry.RequestAttemptFromResponse(resp))
		},
		Rewrite: func() (gatewaygeneration.ErrorResponse, bool) {
			status, typ, message, matched := gatewayhttp.ApplyErrorPassthroughRule(c, provider.Record.Platform, resp.StatusCode, body, resp.StatusCode, "upstream_error", "Upstream request failed")
			return gatewaygeneration.ErrorResponse{Status: status, Type: typ, Message: message}, matched
		},
		Write: func(response gatewaygeneration.ErrorResponse) {
			gatewayhttp.MarkResponseCommitted(c)
			gatewayhttp.WriteGrokMediaErrorResponse(c, response.Status, response.Type, response.Message)
		},
	})
}

// rewriteGrokMediaVideoContentURLs delegates same-task content URL replacement
// for client status output. Recognized protected or signed media URLs become
// the supplied proxy path, while unrelated values remain in the response
// bytes.
func rewriteGrokMediaVideoContentURLs(body []byte, requestID, proxyURL string) []byte {
	return gatewayvideo.RewriteVideoContentURLs(body, requestID, proxyURL, gatewaygrok.GrokMediaCodec().IsGrokMediaVideoContentURL)
}

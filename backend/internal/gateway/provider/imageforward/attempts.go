package imageforward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewaymedia "github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	gemininative "github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
	geminicli "github.com/TokenFlux/TokenRouter/internal/upstream/gemini/codeassist"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/vertex"
)

// attempts.go executes single-provider OpenAI, Gemini, and Grok image exchanges
// without Gin HTTP dependencies, applying shared health, cooldown, and error policy.
// Each platform attempt runs through the same native media executors and error
// resolvers used by the API gateway, consuming borrowed image fields while
// updating provider health, OAuth image-tool cooldowns, Agent Identity recovery,
// and administrator error-passthrough rules.
//
// Recoverable upstream failures produce typed UpstreamFailoverError results so
// gateway/media.RunImages can switch to another candidate provider in the same
// turn. User-input, content-policy, copyright, and no-image rejections produce
// terminal nonretryable classifications with UserError set so scheduler EWMA
// does not penalize healthy providers for user prompts.

// ExecuteIR prepares and executes one selected image route. Both public
// conversion and the creative worker keep the same input IR across attempts.
// A local encoding failure does not count against the selected provider.
func (d *Dependencies) ExecuteIR(ctx context.Context, target *gatewayprovider.ExecutionProvider, req *ir.Request) *AttemptDiagnostics {
	if target == nil || d == nil {
		return &AttemptDiagnostics{TerminalErr: creative.CreativeNonRetryableError("image execution provider is missing")}
	}
	a, err := prepareRequest(target, req)
	if err != nil {
		return &AttemptDiagnostics{
			Losses: a.losses, StatusCode: http.StatusBadRequest, UserError: true,
			ErrorCode:   creative.CreativeErrorCodeInvalidParams,
			TerminalErr: creative.CreativeNonRetryableError("encode image request: %v", err),
		}
	}
	var diag AttemptDiagnostics
	switch target.Record.Platform {
	case capability.PlatformOpenAI:
		diag = d.executeOpenAIAttempt(ctx, target, a)
	case capability.PlatformGemini:
		diag = d.executeGeminiAttempt(ctx, target, a)
	case capability.PlatformGrok:
		diag = d.executeGrokAttempt(ctx, target, a)
	}
	// A completed file closes both retry paths even if the transport failed
	// while waiting for a trailing event. Preserve the error and receipt so
	// HTTP settlement and the worker can handle unsuccessful delivery.
	if diag.ObservedImages > 0 && (diag.FailoverErr != nil || diag.TerminalErr != nil) {
		if failure, ok := errors.AsType[*creative.CreativeUpstreamError](diag.TerminalErr); ok {
			failure.Retryable = false
		} else {
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, diag.ErrorCode, diag.ErrorType, diag.RawMessage, a.prompt, false)
		}
		diag.FailoverErr = nil
		diag.Retryable = false
	}
	diag.FixedImageTier = a.fixedTier
	diag.SentQuality = a.quality
	diag.Losses = append(a.losses, diag.Losses...)
	return &diag
}

// preExchangeContextErr preserves context.Canceled for silent worker shutdown
// or lease loss while classifying execution deadline expiry as a retryable
// UPSTREAM_UNAVAILABLE failure with neutral user diagnostics.
func preExchangeContextErr(ctx context.Context, err error, prompt string) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	return creative.ClassifyCreativeUpstreamFailure(
		http.StatusGatewayTimeout,
		creative.CreativeErrorCodeUpstreamUnavailable,
		"",
		"",
		prompt,
		true,
	)
}

// executeOpenAIAttempt executes one API-key Images or OAuth Responses image-tool
// exchange via openai.ImagesExecutor, applying Agent Identity recovery,
// OpenAIResponseHealth, ImageToolCooldown, and ErrorPassthroughService rules.
func (d *Dependencies) executeOpenAIAttempt(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	a imageAttempt,
) AttemptDiagnostics {
	diag := AttemptDiagnostics{InputImageCount: a.references}
	upstreamModel := a.model
	if d == nil || d.Requests == nil || d.Credentials == nil || d.Transport == nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("openai image execution dependencies are not configured")
		return diag
	}
	endpoint := upstream.OpenAIImagesGenerationsEndpoint
	protocolID := a.operation
	if protocolID == protocol.ProtocolImagesEdits {
		endpoint = upstream.OpenAIImagesEditsEndpoint
	}
	token, _, err := d.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(target))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			diag.Retryable = true
			diag.TerminalErr = preExchangeContextErr(ctx, err, a.prompt)
			return diag
		}
		diag.RawMessage = logredact.SanitizeUpstreamQueries(err.Error())
		diag.Retryable = true
		diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
		return diag
	}

	oauth := target.Route.Protocol() == protocol.ProtocolOpenAIResponses
	expectedGIF := a.gif
	mainModel := target.View().CodexImageResponsesModel()
	var upstreamReq *http.Request
	if oauth {
		if d.ImageResponses == nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("OAuth image Responses builder is unavailable")
			return diag
		}
		oauthCtx := openai.WithOpenAIImagesSelfBuiltRequest(ctx)
		upstreamReq, err = d.ImageResponses(oauthCtx, target, a.body, token)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				diag.Retryable = true
				diag.TerminalErr = preExchangeContextErr(ctx, err, a.prompt)
				return diag
			}
			diag.RawMessage = logredact.SanitizeUpstreamQueries(err.Error())
			diag.Retryable = true
			diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
			return diag
		}
		upstreamReq.Header.Set("Content-Type", "application/json")
		upstreamReq.Header.Set("Accept", "text/event-stream")
		upstreamReq.Header.Set("OpenAI-Beta", "responses=experimental")
	} else {
		targetURL, urlErr := d.Requests.ImagesURL(target, endpoint)
		if urlErr != nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("openai images url invalid: %s", urlErr.Error())
			return diag
		}
		upstreamReq, err = http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(a.body))
		if err != nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("construct openai image request: %v", err)
			return diag
		}
		upstreamReq = upstreamReq.WithContext(upstream.WithHTTPUpstreamProfile(upstreamReq.Context(), upstream.HTTPUpstreamProfileOpenAI))
		if d.Identity != nil {
			authHeaders, headerErr := d.Identity.Headers(ctx, target, token)
			if headerErr != nil {
				if errors.Is(headerErr, context.Canceled) || errors.Is(headerErr, context.DeadlineExceeded) || ctx.Err() != nil {
					diag.Retryable = true
					diag.TerminalErr = preExchangeContextErr(ctx, headerErr, a.prompt)
					return diag
				}
				diag.RawMessage = logredact.SanitizeUpstreamQueries(headerErr.Error())
				diag.Retryable = true
				diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
				return diag
			}
			for key, values := range authHeaders {
				for _, value := range values {
					upstreamReq.Header.Add(key, value)
				}
			}
		} else {
			upstreamReq.Header.Set("Authorization", "Bearer "+token)
		}
		upstreamReq.Header.Set("Content-Type", a.contentType)
		if a.stream {
			upstreamReq.Header.Set("Accept", "text/event-stream")
		} else {
			upstreamReq.Header.Set("Accept", "application/json")
		}
		gatewayprovider.BindExecutionHeadersWithModel(ctx, target, upstreamModel)(upstreamReq.Header)
	}
	if upstreamReq.URL != nil {
		diag.UpstreamURL = logredact.SafeUpstreamURL(upstreamReq.URL.String())
	}

	proxyURL := providerProxyURL(target)
	imageDownload := OutputDownloader(target, d.Requests, d.Transport)

	response := upstream.NewImageResponse(d.ImageLimits)
	responseOpts := openai.ImageResponseOptions{
		StreamInterval: func() time.Duration { return d.StreamIdleTimeout },
		ExpectedGIF:    expectedGIF,
		ExpectedImages: 1,
		Response:       response,
		Consume: func(doc *images.Document) error {
			diag.ServiceTier = doc.ServiceTier
			return diag.consumeImageOutputs(ctx, doc, response, imageDownload.FetchBytes)
		},
		FetchImage: func(rawURL string) (string, error) {
			return imageDownload.FetchBase64(ctx, rawURL)
		},
		EmptyOutput: func([]byte) error {
			return &openai.OpenAIImagesUpstreamError{
				StatusCode: http.StatusBadGateway,
				ErrorType:  "upstream_error",
				Code:       "empty_image_response",
				Message:    "upstream did not return image output",
			}
		},
	}

	retryAgent := false
	streamPrefix := "image_generation"
	if protocolID == protocol.ProtocolImagesEdits {
		streamPrefix = "image_edit"
	}
	mediaTarget := &openai.ImagesTarget{
		ProviderID:     target.Record.ID,
		OAuth:          oauth,
		Model:          upstreamModel,
		ResponseFormat: "b64_json",
		StreamPrefix:   streamPrefix,
		StartedAt:      time.Now(),
		Request:        upstreamReq,
		Options:        responseOpts,
		Enter:          d.Enter,
		Do: func(req *http.Request) (*http.Response, error) {
			return d.Transport.DoWithTLS(req, proxyURL, target.Record.ID, target.Record.Concurrency, d.Requests.TLSProfile(target))
		},
		TransportError: func(transportErr error) error {
			if errors.Is(transportErr, context.Canceled) || errors.Is(transportErr, context.DeadlineExceeded) || ctx.Err() != nil {
				return transportErr
			}
			safeErr := logredact.SanitizeUpstreamQueries(transportErr.Error())
			diag.RawMessage = safeErr
			diag.Retryable = true
			diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
			return diag.FailoverErr
		},
		ReadErrorBody: func(resp *http.Response) []byte {
			if resp == nil || resp.Body == nil {
				return nil
			}
			data, _ := upstream.ReadLimitedBody(resp.Body, 64<<20)
			return data
		},
		RedactErrorBody: func(data []byte) []byte {
			if d.Identity != nil {
				return d.Identity.Redact(ctx, target, data)
			}
			return data
		},
		HTTPError: func(resp *http.Response, respBody []byte) error {
			diag.StatusCode = resp.StatusCode
			if resp.Header != nil {
				diag.RequestID = strings.TrimSpace(resp.Header.Get("x-request-id"))
			}
			if oauth {
				if driverErr := openai.OpenAIImagesMainModelError(resp.StatusCode, respBody, mainModel, upstreamModel); driverErr != nil {
					diag.ErrorCode = driverErr.Code
					diag.ErrorType = driverErr.ErrorType
					diag.RawMessage = driverErr.Message
					d.applyPassthroughRule(target.Record.Platform, resp.StatusCode, respBody, &diag)
					diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, diag.ErrorCode, diag.ErrorType, diag.RawMessage, a.prompt, false)
					return diag.TerminalErr
				}
			}
			upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(respBody)))
			diag.RawMessage = upstreamMsg
			var decision providercore.UpstreamErrorDecision
			recovered, failureErr := gatewaymedia.ResolveImageFailure(gatewaymedia.ImageFailurePorts{
				Recover: func() (bool, error) {
					if !oauth || d.Identity == nil || requeststate.AgentTaskRecoveryTried(ctx) ||
						!d.Identity.UsesAgentIdentity(ctx, target) || !openai.IsAgentTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
						return false, nil
					}
					return true, d.Identity.Recover(ctx, target, target.View().GetCredential("task_id"))
				},
				Failover: func() bool {
					return gatewayprovider.ShouldFailoverOpenAIResponse(resp.StatusCode, upstreamMsg, respBody)
				},
				Observe: func() {},
				ApplyPolicy: func() bool {
					decision = gatewayprovider.ApplyOpenAIResponseHealth(ctx, d.OpenAIHealth, target, resp.StatusCode, resp.Header, respBody, false, upstreamModel)
					return oauth && decision.ShouldReturnGenericError()
				},
				NewFailover: func() error {
					shouldDisable := decision.StopScheduling
					retrySame := !shouldDisable && target.View().IsPoolMode() && target.View().IsPoolModeRetryableStatus(resp.StatusCode)
					if oauth {
						retrySame = decision.RetryableOnSameProvider(gatewayprovider.ExecutionErrorPolicy(target), resp.StatusCode)
					}
					if oauth && resp.StatusCode == http.StatusTooManyRequests {
						return (gatewayprovider.OpenAIFailoverPolicy{Health: d.OpenAIHealth}).NewProviderFailure(
							target, resp.StatusCode, resp.Header, respBody, upstreamMsg, false, retrySame,
						)
					}
					if !oauth && gatewayprovider.IsOpenAIHTTPUpstreamAccessStateError(resp.StatusCode, upstreamMsg, respBody) {
						return gatewayprovider.NewOpenAIUpstreamFailure(resp.StatusCode, resp.Header, respBody, upstreamMsg, retrySame)
					}
					return &forwardcore.UpstreamFailoverError{
						StatusCode:              resp.StatusCode,
						ResponseBody:            respBody,
						RetryableOnSameProvider: retrySame,
					}
				},
				Handle: func() error {
					return d.resolveOpenAIHTTPResponseFailure(ctx, target, resp, respBody, upstreamMsg, upstreamModel, a.prompt, &diag)
				},
			})
			retryAgent = recovered
			if failoverErr, ok := errors.AsType[*forwardcore.UpstreamFailoverError](failureErr); ok {
				diag.FailoverErr = failoverErr
				diag.Retryable = true
			}
			return failureErr
		},
		ResponseError: func(resp *http.Response, _ int, respErr error) error {
			return d.handleOpenAIOAuthBodyError(ctx, target, resp, respErr, upstreamModel, a.prompt, &diag)
		},
	}

	attemptResult, execErr := (openai.ImagesExecutor{}).Execute(
		ctx,
		upstream.AttemptInput{Protocol: protocolID, ResponseModel: a.requestedModel, Stream: false, Target: mediaTarget},
		nil,
	)
	if retryAgent {
		return d.executeOpenAIAttempt(requeststate.WithAgentTaskRecovery(ctx), target, a)
	}
	if diag.RequestID == "" {
		diag.RequestID = strings.TrimSpace(attemptResult.RequestID)
	}
	// Cap reported service tiers before exposing the same receipt to both consumers.
	rawServiceTier := requeststate.FirstNonEmpty(attemptResult.ServiceTier, diag.ServiceTier)
	diag.ServiceTier = completion.ResolveBillingServiceTier("", rawServiceTier).Billing
	diag.observeImagesResult(attemptResult)
	if execErr != nil {
		if diag.FailoverErr != nil || diag.TerminalErr != nil || diag.resultFailure(execErr, response) {
			return diag
		}
		if errors.Is(execErr, context.Canceled) || errors.Is(execErr, context.DeadlineExceeded) {
			diag.Retryable = true
			diag.RawMessage = execErr.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", execErr.Error(), a.prompt, true)
			return diag
		}
		if imageErr, ok := errors.AsType[*openai.OpenAIImagesUpstreamError](execErr); ok {
			diag.StatusCode = imageErr.StatusCode
			diag.ErrorCode = imageErr.Code
			diag.ErrorType = imageErr.ErrorType
			diag.RawMessage = imageErr.ClientMessage()
			if imageErr.SynthesizedFromModelText {
				diag.ErrorCode = creative.CreativeErrorCodeModelNoImage
			} else if imageErr.Code == "invalid_upstream_response" {
				diag.ObservedStatus = response.HTTPStatus
				diag.Detail = response.Detail("parse")
				diag.ErrorCode = creative.CreativeErrorCodeInvalidImageResponse
			}
			// Upstream already returned HTTP 200 before body decoding or GIF URL
			// validation failed; match API gateway media semantics by stopping
			// in-turn failover rather than re-submitting a second billable request.
			classified := creative.ClassifyCreativeUpstreamFailure(imageErr.StatusCode, diag.ErrorCode, imageErr.ErrorType, diag.RawMessage, a.prompt, false)
			diag.UserError = isUserInputErrorCode(classified.Code)
			diag.TerminalErr = classified
			return diag
		}
		diag.TerminalErr = creative.CreativeImageResultError(creative.CreativeErrorCodeInvalidImageOutput, "")
		return diag
	}

	return diag
}

// resolveOpenAIHTTPResponseFailure runs ResolveImageResponseFailure without Gin
// to evaluate cyber warnings, OpenAIResponseHealth, failover eligibility, and
// administrator error-passthrough rules.
func (d *Dependencies) resolveOpenAIHTTPResponseFailure(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	resp *http.Response,
	body []byte,
	upstreamMsg string,
	upstreamModel string,
	prompt string,
	diag *AttemptDiagnostics,
) error {
	var decision providercore.UpstreamErrorDecision
	err := gatewaymedia.ResolveImageResponseFailure(resp.StatusCode, upstreamMsg, gatewaymedia.ImageResponseFailurePorts{
		CyberMessage: func() (string, bool) {
			if !gatewayprovider.IsOpenAICyberWarningPayload(body, upstreamMsg) {
				return "", false
			}
			return gatewayprovider.ExtractOpenAICyberWarningMessage(body, upstreamMsg), true
		},
		Observe: func(_, message string) {
			if strings.TrimSpace(message) != "" {
				diag.RawMessage = message
			}
		},
		Write: func(response gatewaymedia.ErrorResponse) error {
			diag.StatusCode = response.Status
			diag.ErrorType = response.Type
			diag.RawMessage = response.Message
			upErr := openai.OpenAIImagesUpstreamErrorFromHTTP(resp.StatusCode, resp.Header, body)
			if upErr != nil && diag.ErrorCode == "" {
				diag.ErrorCode = upErr.Code
			}
			classified := creative.ClassifyCreativeUpstreamFailure(response.Status, diag.ErrorCode, response.Type, response.Message, prompt, false)
			diag.UserError = isUserInputErrorCode(classified.Code)
			diag.TerminalErr = classified
			return classified
		},
		WrapCyber: func(_ error) error {
			classified := creative.ClassifyCreativeUpstreamFailure(resp.StatusCode, creative.CreativeErrorCodeContentPolicyBlocked, "invalid_request_error", diag.RawMessage, prompt, false)
			diag.UserError = true
			diag.TerminalErr = classified
			return classified
		},
		ApplyPolicy: func() {
			decision = gatewayprovider.ApplyOpenAIResponseHealth(ctx, d.OpenAIHealth, target, resp.StatusCode, resp.Header, body, false, upstreamModel)
		},
		Generic: func() bool { return decision.ShouldReturnGenericError() },
		Failover: func() bool {
			return decision.ShouldFailover(gatewayprovider.ExecutionErrorPolicy(target), resp.StatusCode, gatewayprovider.ShouldFailoverOpenAIResponse(resp.StatusCode, upstreamMsg, body))
		},
		NewFailover: func() error {
			failoverErr := &forwardcore.UpstreamFailoverError{
				StatusCode:              resp.StatusCode,
				ResponseBody:            body,
				RetryableOnSameProvider: decision.RetryableOnSameProvider(gatewayprovider.ExecutionErrorPolicy(target), resp.StatusCode),
			}
			diag.FailoverErr = failoverErr
			diag.Retryable = true
			return failoverErr
		},
		Rewrite: func() (gatewaymedia.ErrorResponse, bool) {
			matched := d.applyPassthroughRule(target.Record.Platform, resp.StatusCode, body, diag)
			if !matched {
				return gatewaymedia.ErrorResponse{}, false
			}
			return gatewaymedia.ErrorResponse{
				Status:  diag.StatusCode,
				Type:    "upstream_error",
				Message: logredact.SanitizeUpstreamQueries(diag.RawMessage),
			}, true
		},
		DefaultResponse: func() error {
			upErr := openai.OpenAIImagesUpstreamErrorFromHTTP(resp.StatusCode, resp.Header, body)
			code := ""
			typ := ""
			msg := upstreamMsg
			if upErr != nil {
				code = upErr.Code
				typ = upErr.ErrorType
				if strings.TrimSpace(upErr.ClientMessage()) != "" {
					msg = upErr.ClientMessage()
				}
			}
			diag.ErrorCode = code
			diag.ErrorType = typ
			diag.RawMessage = msg
			classified := creative.ClassifyCreativeUpstreamFailure(resp.StatusCode, code, typ, msg, prompt, false)
			diag.UserError = isUserInputErrorCode(classified.Code)
			diag.TerminalErr = classified
			return classified
		},
	})
	return err
}

// handleOpenAIOAuthBodyError classifies post-header OAuth Responses stream or
// tool failures, applying ImageToolCooldown when image_generation_unavailable
// carries structured upstream evidence and categorizing model text replies as
// nonretryable MODEL_NO_IMAGE_RETURNED outcomes.
func (d *Dependencies) handleOpenAIOAuthBodyError(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	resp *http.Response,
	err error,
	upstreamModel string,
	prompt string,
	diag *AttemptDiagnostics,
) error {
	headers := http.Header(nil)
	if resp != nil && resp.Header != nil {
		headers = resp.Header.Clone()
		if diag.RequestID == "" {
			diag.RequestID = strings.TrimSpace(resp.Header.Get("x-request-id"))
		}
	}
	if code, message, ok := openai.OpenAIUpstreamStreamReadErrorDetails(err); ok {
		statusCode := http.StatusBadGateway
		responseBody := []byte(fmt.Sprintf(`{"error":{"type":"upstream_error","code":%q,"message":%q}}`, code, message))
		decision := gatewayprovider.ApplyOpenAIResponseHealth(ctx, d.OpenAIHealth, target, statusCode, headers, responseBody, false, upstreamModel)
		diag.StatusCode = statusCode
		diag.ErrorCode = code
		diag.RawMessage = message
		if decision.ShouldFailover(gatewayprovider.ExecutionErrorPolicy(target), statusCode, true) {
			diag.Retryable = true
			failoverErr := &forwardcore.UpstreamFailoverError{
				StatusCode:              statusCode,
				ResponseBody:            responseBody,
				ResponseHeaders:         headers,
				RetryableOnSameProvider: decision.RetryableOnSameProvider(gatewayprovider.ExecutionErrorPolicy(target), statusCode),
			}
			diag.FailoverErr = failoverErr
			return failoverErr
		}
		diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(statusCode, code, "upstream_error", message, prompt, false)
		return diag.TerminalErr
	}

	var upstreamErr *openai.OpenAIImagesUpstreamError
	if !errors.As(err, &upstreamErr) {
		return err
	}
	if diag.RequestID == "" {
		diag.RequestID = strings.TrimSpace(upstreamErr.UpstreamRequestID)
	}
	diag.StatusCode = upstreamErr.StatusCode
	diag.ErrorCode = upstreamErr.Code
	diag.ErrorType = upstreamErr.ErrorType
	diag.RawMessage = upstreamErr.ClientMessage()

	// Plain-text conversational replies from the OAuth Responses carrier model
	// carry Code == "image_generation_unavailable" with SynthesizedFromModelText.
	// Classify them before health recording or failover so healthy accounts are
	// not penalized and ambiguous prompts do not fan out across providers.
	if upstreamErr.SynthesizedFromModelText {
		classified := creative.ClassifyCreativeUpstreamFailure(
			http.StatusOK,
			creative.CreativeErrorCodeModelNoImage,
			upstreamErr.ErrorType,
			upstreamErr.ClientMessage(),
			prompt,
			false,
		)
		diag.ErrorCode = creative.CreativeErrorCodeModelNoImage
		diag.UserError = true
		diag.TerminalErr = classified
		return classified
	}

	responseBody := openai.OpenAIImagesUpstreamErrorResponseBody(upstreamErr)
	decision := gatewayprovider.ApplyOpenAIResponseHealth(ctx, d.OpenAIHealth, target, upstreamErr.StatusCode, headers, responseBody, false, upstreamModel)

	if upstreamErr.Code == "image_generation_unavailable" {
		if d.ImageCooldown != nil {
			d.ImageCooldown.Apply(ctx, gatewayprovider.ExecutionRecord(target))
		}
		diag.Retryable = true
		failoverErr := (gatewayprovider.OpenAIFailoverPolicy{Health: d.OpenAIHealth}).NewProviderFailure(
			target,
			upstreamErr.StatusCode,
			headers,
			responseBody,
			upstreamErr.ClientMessage(),
			false,
			false,
		)
		diag.FailoverErr = failoverErr
		return failoverErr
	}

	retryable := decision.ShouldFailover(gatewayprovider.ExecutionErrorPolicy(target), upstreamErr.StatusCode, openai.IsOpenAIImagesRetryableUpstreamError(upstreamErr))
	if retryable {
		shouldDisable := decision.StopScheduling
		diag.Retryable = true
		failoverErr := (gatewayprovider.OpenAIFailoverPolicy{Health: d.OpenAIHealth}).NewProviderFailure(
			target,
			upstreamErr.StatusCode,
			headers,
			responseBody,
			upstreamErr.ClientMessage(),
			shouldDisable,
			!shouldDisable && target.View().IsPoolMode() && target.View().IsPoolModeRetryableStatus(upstreamErr.StatusCode),
		)
		diag.FailoverErr = failoverErr
		return failoverErr
	}

	classified := creative.ClassifyCreativeUpstreamFailure(upstreamErr.StatusCode, upstreamErr.Code, upstreamErr.ErrorType, upstreamErr.ClientMessage(), prompt, false)
	diag.UserError = isUserInputErrorCode(classified.Code)
	diag.TerminalErr = classified
	return classified
}

// executeGeminiAttempt runs one Gemini GenerateContent image exchange, updating
// GeminiErrorObserver on HTTP >= 400 responses while keeping HTTP 200 safety,
// recitation, and no-image rejections out of provider cooldown accounting.
func (d *Dependencies) executeGeminiAttempt(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	a imageAttempt,
) AttemptDiagnostics {
	diag := AttemptDiagnostics{InputImageCount: a.references}
	upstreamModel := a.model
	if d == nil || d.Requests == nil || d.Transport == nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("gemini image execution dependencies are not configured")
		return diag
	}
	proxyURL := providerProxyURL(target)

	var transportStatus int
	var transportMsg string
	response := upstream.NewImageResponse(d.ImageLimits)
	options := gemininative.ImageOptions{
		Response: response,
		Request: gemininative.RequestPlan{
			Mode:    gemininative.CredentialMode(target.Record.Type),
			Model:   upstreamModel,
			APIKey:  func() string { return strings.TrimSpace(target.View().GetCredential("api_key")) },
			BaseURL: func() string { return target.View().GetGeminiBaseURL(geminicli.AIStudioBaseURL) },
			ValidateURL: func(raw string) (string, error) {
				validated, err := d.Requests.ValidateBaseURL(raw)
				if err != nil {
					return "", err
				}
				if strings.TrimSpace(validated) == "" {
					return "", errors.New("gemini base url is empty")
				}
				return validated, nil
			},
			VertexURL: func(action string, stream bool) (string, error) {
				return vertex.BuildVertexGeminiURL(
					gatewayprovider.ExecutionProtocolRecord(target).VertexProjectID(vertex.ServiceAccountProjectID),
					gatewayprovider.ExecutionProtocolRecord(target).VertexLocation(upstreamModel),
					upstreamModel, action, stream,
				)
			},
			ApplyHeaders: gatewayprovider.BindExecutionHeadersWithModel(ctx, target, upstreamModel),
		},
		Do: func(req *http.Request) (*http.Response, error) {
			return d.Transport.Do(req, proxyURL, target.Record.ID, target.Record.Concurrency)
		},
		HTTPError: func(status int, message string) error {
			transportStatus = status
			transportMsg = message
			return fmt.Errorf("gemini http status %d: %s", status, message)
		},
		Invalid: func(format string, args ...any) error {
			return creative.CreativeNonRetryableError(format, args...)
		},
		ErrorMessage: upstream.ExtractErrorMessage,
		Enter:        d.Enter,
	}
	if d.GeminiTokens != nil {
		options.Request.Token = func(tokenCtx context.Context) (gemininative.TokenSnapshot, error) {
			token, err := gatewayprovider.ExecutionToken(tokenCtx, d.GeminiTokens, target)
			return gemininative.TokenSnapshot{AccessToken: token, ProjectID: target.View().GetCredential("project_id")}, err
		}
	}

	exchange, err := gemininative.GenerateImagesDetailed(ctx, a.body, options)
	diag.StatusCode = exchange.StatusCode
	diag.RequestID = exchange.RequestID
	diag.ModelVersion = exchange.ModelVersion
	if len(exchange.Outputs) > 0 {
		diag.acceptImage(exchange.Outputs[0], images.Item{}, 0)
	}
	var usage *ir.Usage
	if exchange.Usage != nil {
		usage = new(ir.UsageFromTokenUsage(*exchange.Usage))
	}
	diag.projectResult(usage)
	if exchange.TargetURL != "" {
		diag.UpstreamURL = logredact.SafeUpstreamURL(exchange.TargetURL)
	}
	if err != nil {
		if diag.resultFailure(err, response) {
			return diag
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			diag.Retryable = true
			diag.RawMessage = ctxErr.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", ctxErr.Error(), a.prompt, true)
			return diag
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			diag.Retryable = true
			diag.RawMessage = err.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", err.Error(), a.prompt, true)
			return diag
		}
		if semErr, ok := errors.AsType[*gemininative.ImageSemanticError](err); ok {
			diag.ErrorCode = semErr.Category
			diag.ErrorType = semErr.Reason
			diag.RawMessage = semErr.Message
			if semErr.Retryable {
				diag.Retryable = true
				diag.FailoverErr = &forwardcore.UpstreamFailoverError{
					StatusCode:              http.StatusBadGateway,
					ResponseHeaders:         exchange.Headers,
					RetryableOnSameProvider: target.View().IsPoolMode(),
				}
				return diag
			}
			diag.UserError = true
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(http.StatusOK, semErr.Category, semErr.Reason, semErr.Message, a.prompt, false)
			return diag
		}
		if localNonRetry, ok := errors.AsType[*creative.CreativeUpstreamError](err); ok {
			diag.TerminalErr = localNonRetry
			return diag
		}

		status := exchange.StatusCode
		if transportStatus > 0 {
			status = transportStatus
		} else if status == 0 {
			status = http.StatusBadGateway
		}
		diag.StatusCode = status
		diag.RawMessage = logredact.SanitizeUpstreamQueries(strings.TrimSpace(transportMsg))
		if exchange.StatusCode >= http.StatusBadRequest && d.GeminiHealth != nil {
			d.GeminiHealth.Observe(ctx, &target.Record, exchange.StatusCode, exchange.Headers, exchange.ErrorBody, provideradapter.HealthObservation{
				Status:         exchange.StatusCode,
				Headers:        exchange.Headers,
				Body:           exchange.ErrorBody,
				Model:          upstreamModel,
				ModelProvided:  true,
				EffectiveModel: upstreamModel,
				ImagesEndpoint: true,
			})
		}

		classified := creative.ClassifyCreativeUpstreamFailure(status, "", "", diag.RawMessage, a.prompt, shouldFailoverGeminiHTTP(status))
		if shouldFailoverGeminiHTTP(status) && !isUserInputErrorCode(classified.Code) {
			diag.Retryable = true
			retrySame := target.View().IsPoolMode() && target.View().IsPoolModeRetryableStatus(status)
			diag.FailoverErr = &forwardcore.UpstreamFailoverError{
				StatusCode:              max(status, http.StatusBadGateway),
				ResponseBody:            exchange.ErrorBody,
				ResponseHeaders:         exchange.Headers,
				RetryableOnSameProvider: retrySame,
			}
			return diag
		}
		if len(exchange.ErrorBody) > 0 {
			if d.applyPassthroughRule(target.Record.Platform, status, exchange.ErrorBody, &diag) {
				classified = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, "", "upstream_error", diag.RawMessage, a.prompt, false)
			}
		}
		diag.UserError = isUserInputErrorCode(classified.Code)
		diag.TerminalErr = classified
		return diag
	}

	return diag
}

// shouldFailoverGeminiHTTP reports whether an HTTP status from Gemini warrants
// trying another candidate provider in the group.
func shouldFailoverGeminiHTTP(status int) bool {
	return status == 0 || status == http.StatusUnauthorized || status == http.StatusForbidden ||
		status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

// executeGrokAttempt checks Grok media eligibility and runs one xAI image
// generation or edit exchange via grok.MediaExecutor, applying GrokHealth,
// content-policy classification, and ErrorPassthroughService rules.
func (d *Dependencies) executeGrokAttempt(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	a imageAttempt,
) AttemptDiagnostics {
	diag := AttemptDiagnostics{InputImageCount: a.references}
	upstreamModel := a.model
	if d == nil || d.Credentials == nil || d.Transport == nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("grok image execution dependencies are not configured")
		return diag
	}
	eligible, reason, probeErr := gatewayprovider.CheckGrokMediaEligibility(ctx, target, d.GrokProber)
	if !eligible && (d.GrokProber != nil || reason != "billing_probe_unavailable") {
		diag.RawMessage = reason
		if probeErr != nil {
			diag.RawMessage = logredact.SanitizeUpstreamQueries(probeErr.Error())
		}
		diag.Retryable = true
		diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}
		return diag
	}

	endpoint := grok.GrokMediaEndpointImagesGenerations
	if a.operation == protocol.ProtocolImagesEdits {
		endpoint = grok.GrokMediaEndpointImagesEdits
	}
	targetURL, urlErr := d.Routes.Media(target, endpoint, "")
	if urlErr != nil {
		diag.RawMessage = logredact.SanitizeUpstreamQueries(urlErr.Error())
		diag.Retryable = true
		diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
		return diag
	}
	diag.UpstreamURL = logredact.SafeUpstreamURL(targetURL)

	token, _, tokenErr := d.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(target))
	if tokenErr != nil {
		if errors.Is(tokenErr, context.Canceled) || errors.Is(tokenErr, context.DeadlineExceeded) || ctx.Err() != nil {
			diag.Retryable = true
			diag.TerminalErr = preExchangeContextErr(ctx, tokenErr, a.prompt)
			return diag
		}
		diag.RawMessage = logredact.SanitizeUpstreamQueries(tokenErr.Error())
		diag.Retryable = true
		diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
		return diag
	}

	var cliHeaders func(http.Header)
	if target.View().IsGrokOAuth() && gatewayprovider.GrokMediaCodec().IsGrokCLIProxyTarget(targetURL) {
		cliHeaders = grok.ApplyCLIHeaders
	}
	req, reqErr := grok.BuildMediaRequest(
		ctx,
		endpoint,
		targetURL,
		token,
		a.contentType,
		a.body,
		cliHeaders,
		gatewayprovider.BindExecutionHeadersWithModel(ctx, target, upstreamModel),
	)
	if reqErr != nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("build grok media request: %v", reqErr)
		return diag
	}

	proxyURL := providerProxyURL(target)
	response := upstream.NewImageResponse(d.ImageLimits)

	grokTarget := &grok.MediaTarget{
		ProviderID: target.Record.ID,
		Endpoint:   endpoint,
		Request:    req,
		StartedAt:  time.Now(),
		Enter:      d.Enter,
		Do: func(httpReq *http.Request) (*http.Response, error) {
			return d.Transport.Do(httpReq, proxyURL, target.Record.ID, target.Record.Concurrency)
		},
		AfterExchange: func(_ time.Duration, exchangeErr error) error {
			if exchangeErr == nil || errors.Is(exchangeErr, context.Canceled) || errors.Is(exchangeErr, context.DeadlineExceeded) || ctx.Err() != nil {
				return exchangeErr
			}
			diag.RawMessage = logredact.SanitizeUpstreamQueries(exchangeErr.Error())
			diag.Retryable = true
			diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
			return diag.FailoverErr
		},
		BeforeResponse: func(resp *http.Response) (bool, error) {
			diag.StatusCode = resp.StatusCode
			if resp.Header != nil {
				diag.RequestID = requeststate.FirstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("xai-request-id"))
			}
			if resp.StatusCode >= 400 {
				return true, d.handleGrokHTTPError(ctx, target, resp, upstreamModel, a.prompt, &diag)
			}
			if d.GrokHealth != nil {
				d.GrokHealth.ObserveResponse(ctx, target.View(), resp.Header, resp.StatusCode, upstreamModel)
			}
			return false, nil
		},
		ImageResponse: response,
		ConsumeImage: func(doc *images.Document) error {
			err := diag.consumeImageOutputs(ctx, doc, response, OutputDownloader(target, d.Requests, d.Transport).FetchBytes)
			diag.ServedImageQuality = grok.ServedImageQuality(doc.Body)
			if diag.Response != nil {
				diag.Response.Parts[0].Media.Quality = diag.ServedImageQuality
			}
			return err
		},
	}

	result, execErr := (grok.MediaExecutor{}).Execute(
		ctx,
		upstream.AttemptInput{Protocol: a.operation, Body: a.body, ResponseModel: upstreamModel, Target: grokTarget},
		nil,
	)
	diag.observeImagesResult(result)
	if execErr != nil {
		if diag.FailoverErr != nil || diag.TerminalErr != nil || diag.resultFailure(execErr, response) {
			return diag
		}
		if missing, ok := errors.AsType[*grok.MissingImageOutput](execErr); ok {
			diag.StatusCode = http.StatusBadGateway
			diag.RawMessage = missing.Error()
			diag.Retryable = true
			diag.FailoverErr = &forwardcore.UpstreamFailoverError{
				StatusCode:      http.StatusBadGateway,
				ResponseBody:    missing.Body,
				ResponseHeaders: missing.Headers,
			}
			return diag
		}
		if errors.Is(execErr, context.Canceled) || errors.Is(execErr, context.DeadlineExceeded) {
			diag.Retryable = true
			diag.RawMessage = execErr.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", execErr.Error(), a.prompt, true)
			return diag
		}
		diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, "", "", execErr.Error(), a.prompt, true)
		return diag
	}

	return diag
}

// handleGrokHTTPError evaluates GrokHealth, IsGrokContentPolicyRejection,
// failover metadata, and administrator passthrough rules for status >= 400.
func (d *Dependencies) handleGrokHTTPError(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	resp *http.Response,
	upstreamModel string,
	prompt string,
	diag *AttemptDiagnostics,
) error {
	var body []byte
	if resp != nil && resp.Body != nil {
		body, _ = upstream.ReadLimitedBody(resp.Body, 64<<20)
	}
	decision := gatewayprovider.ApplyGrokExecutionHealth(ctx, d.GrokHealth, target, resp.StatusCode, resp.Header, body, "", upstreamModel)
	upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(body)))
	if upstreamMsg == "" {
		upstreamMsg = fmt.Sprintf("xAI upstream returned status %d", resp.StatusCode)
	}
	diag.RawMessage = upstreamMsg

	return gatewaymedia.ResolveGrokFailure(resp.StatusCode, upstreamMsg, gatewaymedia.GrokFailurePorts{
		ContentRejection: func() (bool, string) {
			if !grok.IsGrokContentPolicyRejection(resp.StatusCode, body) {
				return false, ""
			}
			return true, gatewayprovider.GrokContentPolicyClientMessage(body)
		},
		Generic: decision.ShouldReturnGenericError,
		Failover: func() bool {
			return decision.ShouldFailover(gatewayprovider.ExecutionErrorPolicy(target), resp.StatusCode, gatewayprovider.ShouldFailoverGrokResponse(resp.StatusCode, body))
		},
		Retry: func() gatewaymedia.GrokRetry {
			retryable, delay, deadline, maximum := gatewayprovider.GrokSameProviderRetryMetadata(target, resp.StatusCode, body)
			return gatewaymedia.GrokRetry{
				Retryable:       retryable,
				PolicyRetryable: decision.RetryableOnSameProvider(gatewayprovider.ExecutionErrorPolicy(target), resp.StatusCode),
				Delay:           delay,
				Deadline:        deadline,
				Maximum:         maximum,
			}
		},
		Observe: func(_, message string) {
			if strings.TrimSpace(message) != "" {
				diag.RawMessage = message
			}
		},
		Rewrite: func() (gatewaymedia.ErrorResponse, bool) {
			if !d.applyPassthroughRule(target.Record.Platform, resp.StatusCode, body, diag) {
				return gatewaymedia.ErrorResponse{}, false
			}
			return gatewaymedia.ErrorResponse{
				Status:  diag.StatusCode,
				Type:    "upstream_error",
				Message: diag.RawMessage,
			}, true
		},
		Write: func(response gatewaymedia.ErrorResponse) {
			code := ""
			if response.Status == http.StatusForbidden && grok.IsGrokContentPolicyRejection(resp.StatusCode, body) {
				code = creative.CreativeErrorCodeContentPolicyBlocked
			}
			classified := creative.ClassifyCreativeUpstreamFailure(response.Status, code, response.Type, response.Message, prompt, false)
			diag.UserError = isUserInputErrorCode(classified.Code)
			diag.TerminalErr = classified
		},
		NewFailover: func(retry gatewaymedia.GrokRetry, transient bool) error {
			failoverErr := &forwardcore.UpstreamFailoverError{
				StatusCode:                resp.StatusCode,
				ResponseBody:              body,
				ResponseHeaders:           resp.Header.Clone(),
				RetryableOnSameProvider:   retry.Retryable || retry.PolicyRetryable,
				RequestScopedTransient:    transient,
				SameProviderRetryDelay:    retry.Delay,
				SameProviderRetryDeadline: retry.Deadline,
				SameProviderRetryMax:      retry.Maximum,
			}
			diag.Retryable = true
			diag.FailoverErr = failoverErr
			return failoverErr
		},
	})
}

// applyPassthroughRule evaluates ErrorPassthroughService rules without Gin and
// updates diag status, message, and monitoring/SLA exclusion flags on match.
func (d *Dependencies) applyPassthroughRule(platform string, upstreamStatus int, body []byte, diag *AttemptDiagnostics) bool {
	if d == nil || d.ErrorRules == nil || diag == nil {
		return false
	}
	status, _, msg, rule, matched := d.ErrorRules.ResolveResponse(
		platform,
		upstreamStatus,
		body,
		http.StatusBadGateway,
		"upstream_error",
		diag.RawMessage,
		upstream.ExtractErrorMessage,
	)
	if !matched {
		return false
	}
	diag.StatusCode = status
	diag.RawMessage = msg
	if rule != nil {
		if rule.SkipMonitoring {
			diag.SkipOps = true
		}
		if rule.SkipSLA {
			diag.ExcludeSLA = true
		}
	}
	return true
}

// isUserInputErrorCode reports whether a classified creative error code
// describes prompt, content-policy, copyright, or media-input issues that
// should not penalize provider scheduling health.
func isUserInputErrorCode(code string) bool {
	switch code {
	case creative.CreativeErrorCodeContentPolicyBlocked,
		creative.CreativeErrorCodeCopyrightBlocked,
		creative.CreativeErrorCodeModelNoImage,
		creative.CreativeErrorCodeUnsupportedImage,
		creative.CreativeErrorCodeInvalidParams:
		return true
	default:
		return false
	}
}

// resultFailure handles deterministic failures before retry and health policy.
// A successful upstream HTTP exchange can still be a local 502.
func (diag *AttemptDiagnostics) resultFailure(err error, response *upstream.ImageResponse) bool {
	failure, ok := errors.AsType[*upstream.ImageFailure](err)
	if !ok {
		return false
	}
	// An invalid inline file never established a billable final image.
	// Keep the usage evidence and terminal classification for diagnostics.
	if failure.Code == upstream.InvalidImageOutputCode && diag.Response == nil {
		diag.ObservedImages = 0
		diag.ImageOutputSizes = nil
	}
	diag.ObservedStatus = response.HTTPStatus
	diag.StatusCode = http.StatusBadGateway
	diag.RawMessage = failure.Message
	diag.ErrorCode = failure.Code
	diag.Detail = response.Detail(failure.Stage)
	diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, failure.Code, "upstream_error", failure.Message, "", false)
	return true
}

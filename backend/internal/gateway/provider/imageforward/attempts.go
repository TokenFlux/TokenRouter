package imageforward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewaymedia "github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wireopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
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

// ExecuteSingle runs one isolated provider exchange without multi-provider
// failover orchestration and returns outputs, usage, or the classified error.
func (d *Dependencies) ExecuteSingle(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
	upstreamModel string,
) (*creative.CreativeExecuteResult, error) {
	diag := d.executeProviderAttempt(ctx, target, run, payload, upstreamModel)
	if diag.TerminalErr != nil {
		return nil, diag.TerminalErr
	}
	if diag.FailoverErr != nil {
		return nil, creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, diag.ErrorCode, diag.ErrorType, diag.RawMessage, payload.Prompt, true)
	}
	var providerID int64
	var platform string
	if target != nil {
		providerID = target.Record.ID
		platform = target.Record.Platform
	}
	return &creative.CreativeExecuteResult{
		ServedImageQuality: diag.ServedImageQuality, Outputs: diag.Outputs,
		ProviderID:    providerID,
		Platform:      platform,
		UpstreamModel: upstreamModel,
		ServiceTier:   diag.ServiceTier,
		Usage:         diag.Usage,
	}, nil
}

// executeProviderAttempt dispatches one prepared attempt according to target's
// platform and returns normalized outputs, token usage, or failure diagnostics.
func (d *Dependencies) executeProviderAttempt(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
	upstreamModel string,
) attemptDiagnostics {
	if target == nil {
		return attemptDiagnostics{
			TerminalErr: creative.CreativeNonRetryableError("image execution provider is missing"),
		}
	}
	switch target.Record.Platform {
	case capability.PlatformOpenAI:
		return d.executeOpenAIAttempt(ctx, target, run, payload, upstreamModel)
	case capability.PlatformGemini:
		return d.executeGeminiAttempt(ctx, target, run, payload, upstreamModel)
	case capability.PlatformGrok:
		return d.executeGrokAttempt(ctx, target, run, payload, upstreamModel)
	default:
		return attemptDiagnostics{
			TerminalErr: creative.CreativeNonRetryableError("unsupported image execution platform %s", target.Record.Platform),
		}
	}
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
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
	upstreamModel string,
) attemptDiagnostics {
	var diag attemptDiagnostics
	if d == nil || d.Requests == nil || d.Credentials == nil || d.Transport == nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("openai image execution dependencies are not configured")
		return diag
	}
	endpoint := upstream.OpenAIImagesGenerationsEndpoint
	protocolID := protocol.ProtocolImagesGenerations
	if run.Operation != creative.CreativeOperationGenerate {
		endpoint = upstream.OpenAIImagesEditsEndpoint
		protocolID = protocol.ProtocolImagesEdits
	}
	var media *modelcatalog.MediaCapabilities
	if target != nil && target.Capabilities != nil && target.Capabilities.Target.Model == upstreamModel {
		media = target.Capabilities.Attributes.Media
	} else if d.Attributes != nil {
		if resolved, resolveErr := gatewayprovider.ResolveModelAttributes(ctx, target, upstreamModel, d.Attributes, string(protocolID)); resolveErr == nil {
			media = resolved.Attributes.Media
		}
	}
	body, contentType, err := BuildOpenAIRequest(run, payload, upstreamModel, media)
	if err != nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("encode openai image request: %v", err)
		return diag
	}

	token, _, err := d.Credentials.Resolve(ctx, gatewayprovider.ExecutionRecord(target))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			diag.Retryable = true
			diag.TerminalErr = preExchangeContextErr(ctx, err, payload.Prompt)
			return diag
		}
		diag.RawMessage = logredact.SanitizeUpstreamQueries(err.Error())
		diag.Retryable = true
		diag.FailoverErr = &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
		return diag
	}

	oauth := target.View().IsOpenAIOAuthLike()
	expectedGIF := ResolveRequestedOutputFormat(run, payload) == "gif" || run.FrameCount > 0
	mainModel := target.View().CodexImageResponsesModel()
	var upstreamReq *http.Request
	if oauth {
		parsed, parseErr := upstream.ParseImageRequest(endpoint, contentType, body)
		if parseErr != nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("parse image request for OAuth bridge: %v", parseErr)
			return diag
		}
		responsesBody, buildErr := openai.BuildOpenAIImagesResponsesRequest(parsed, upstreamModel, mainModel, media)
		if buildErr != nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("build OAuth image tool request: %v", buildErr)
			return diag
		}
		if d.ImageResponses == nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("OAuth image Responses builder is unavailable")
			return diag
		}
		oauthCtx := openai.WithOpenAIImagesSelfBuiltRequest(ctx)
		upstreamReq, err = d.ImageResponses(oauthCtx, target, responsesBody, token)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				diag.Retryable = true
				diag.TerminalErr = preExchangeContextErr(ctx, err, payload.Prompt)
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
		useUpstreamStream := false
		if !expectedGIF {
			mode, modeErr := gatewayprovider.ExecutionProtocolRecord(target).ImageStreamMode(protocolID)
			if modeErr != nil {
				diag.TerminalErr = creative.CreativeNonRetryableError("invalid provider image stream mode")
				return diag
			}
			body, contentType, err = upstream.RewriteImageRequest(body, contentType, upstreamModel, mode, false)
			if err != nil {
				diag.TerminalErr = creative.CreativeNonRetryableError("rewrite openai image request: %v", err)
				return diag
			}
			useUpstreamStream = mode.UpstreamStream(false)
		}
		targetURL, urlErr := d.Requests.ImagesURL(target, endpoint)
		if urlErr != nil {
			diag.TerminalErr = creative.CreativeNonRetryableError("openai images url invalid: %s", urlErr.Error())
			return diag
		}
		upstreamReq, err = http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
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
					diag.TerminalErr = preExchangeContextErr(ctx, headerErr, payload.Prompt)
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
		if strings.TrimSpace(contentType) != "" {
			upstreamReq.Header.Set("Content-Type", contentType)
		}
		if useUpstreamStream {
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
	imageDownload := openai.ImageBackfillOptions{
		ValidateURL: d.Requests.ValidateBaseURL,
		Do: func(req *http.Request) (*http.Response, error) {
			req = req.WithContext(telemetry.WithoutRequestCapture(req.Context()))
			return d.Transport.Do(req, proxyURL, target.Record.ID, target.Record.Concurrency)
		},
	}

	response := upstream.NewImageResponse(d.ImageLimits)
	responseOpts := openai.ImageResponseOptions{
		ExpectedGIF:    expectedGIF,
		ExpectedImages: 1,
		Response:       response,
		Consume: func(doc *upstream.ImageDocument) error {
			outputs, err := consumeImageOutputs(ctx, doc, response, imageDownload.FetchBase64)
			if err != nil {
				return err
			}
			diag.Outputs = outputs
			diag.ModelVersion = strings.TrimSpace(gjson.GetBytes(doc.Body, "model").String())
			diag.ServiceTier = strings.TrimSpace(gjson.GetBytes(doc.Body, "service_tier").String())
			return nil
		},
		FetchImage: func(rawURL string) (string, error) {
			return imageDownload.FetchBase64(ctx, rawURL)
		},
		Backfill:            func(b []byte) []byte { return b },
		ResponseHeaders:     func(http.Header, http.Header) {},
		ClassifyReadError:   func(readErr error) error { return readErr },
		ObserveError:        func(int, string, string) {},
		ObserveStreamError:  func(*openai.OpenAIImagesUpstreamError) {},
		WriteHTTPError:      func(*openai.OpenAIImagesUpstreamError) bool { return false },
		Summary:             func([]byte) string { return "" },
		AdjustedWrittenSize: func() int { return 0 },
		EmptyOutput: func([]byte) error {
			return &openai.OpenAIImagesUpstreamError{
				StatusCode: http.StatusBadGateway,
				ErrorType:  "upstream_error",
				Code:       "empty_image_response",
				Message:    "upstream did not return image output",
			}
		},
		Logf: func(string, ...any) {},
	}

	retryAgent := false
	streamPrefix := "image_generation"
	if protocolID == protocol.ProtocolImagesEdits {
		streamPrefix = "image_edit"
	}
	requestedModel := run.RequestedModel
	if requestedModel == "" {
		requestedModel = run.Model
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
					diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, diag.ErrorCode, diag.ErrorType, diag.RawMessage, payload.Prompt, false)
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
					return d.resolveOpenAIHTTPResponseFailure(ctx, target, resp, respBody, upstreamMsg, upstreamModel, payload.Prompt, &diag)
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
			return d.handleOpenAIOAuthBodyError(ctx, target, resp, respErr, upstreamModel, payload.Prompt, &diag)
		},
	}

	attemptResult, execErr := (openai.ImagesExecutor{}).Execute(
		ctx,
		upstream.AttemptInput{Protocol: protocolID, ResponseModel: requestedModel, Stream: false, Target: mediaTarget},
		nil,
	)
	if retryAgent {
		return d.executeOpenAIAttempt(requeststate.WithAgentTaskRecovery(ctx), target, run, payload, upstreamModel)
	}
	if diag.RequestID == "" {
		diag.RequestID = strings.TrimSpace(attemptResult.RequestID)
	}
	if execErr != nil {
		if diag.FailoverErr != nil || diag.TerminalErr != nil || diag.resultFailure(execErr, response) {
			return diag
		}
		if errors.Is(execErr, context.Canceled) || errors.Is(execErr, context.DeadlineExceeded) {
			diag.Retryable = true
			diag.RawMessage = execErr.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", execErr.Error(), payload.Prompt, true)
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
			classified := creative.ClassifyCreativeUpstreamFailure(imageErr.StatusCode, diag.ErrorCode, imageErr.ErrorType, diag.RawMessage, payload.Prompt, false)
			diag.UserError = isUserInputErrorCode(classified.Code)
			diag.TerminalErr = classified
			return diag
		}
		diag.TerminalErr = creative.CreativeImageResultError(creative.CreativeErrorCodeInvalidImageOutput, "")
		return diag
	}

	diag.Usage = normalizeAttemptTokenUsage(attemptResult, true)
	rawServiceTier := requeststate.FirstNonEmpty(attemptResult.ServiceTier, diag.ServiceTier)
	// Creative Studio never requests elevated service tiers; cap observed billing
	// tiers to the requested standard rank so upstream relays cannot force Fast rates.
	diag.ServiceTier = completion.ResolveBillingServiceTier("", rawServiceTier).Billing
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
	diag *attemptDiagnostics,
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
	diag *attemptDiagnostics,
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
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
	upstreamModel string,
) attemptDiagnostics {
	var diag attemptDiagnostics
	if run.Operation == creative.CreativeOperationInpaint {
		diag.UserError = true
		diag.TerminalErr = creative.CreativeNonRetryableError("gemini protocol does not support masked inpaint")
		return diag
	}
	if d == nil || d.Requests == nil || d.Transport == nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("gemini image execution dependencies are not configured")
		return diag
	}
	request := BuildGeminiRequest(run, payload)
	proxyURL := providerProxyURL(target)

	var transportStatus int
	var transportMsg string
	response := upstream.NewImageResponse(d.ImageLimits)
	options := gemininative.ImageOptions{
		Response:    response,
		Mode:        gemininative.CredentialMode(target.Record.Type),
		Model:       upstreamModel,
		ProjectID:   target.View().GetCredential("project_id"),
		APIKey:      func() string { return target.View().GetCredential("api_key") },
		BaseURL:     func() string { return target.View().GetGeminiBaseURL(geminicli.AIStudioBaseURL) },
		ValidateURL: d.Requests.ValidateBaseURL,
		ValidateGeminiBaseURL: func(raw string) (string, error) {
			validated, err := d.Requests.ValidateBaseURL(raw)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(validated) == "" {
				return "", errors.New("gemini base url is empty")
			}
			return validated, nil
		},
		VertexURL: func() (string, error) {
			return vertex.BuildVertexGeminiURL(
				gatewayprovider.ExecutionProtocolRecord(target).VertexProjectID(vertex.ServiceAccountProjectID),
				gatewayprovider.ExecutionProtocolRecord(target).VertexLocation(upstreamModel),
				upstreamModel,
				"generateContent",
				false,
			)
		},
		ApplyHeaders: gatewayprovider.BindExecutionHeadersWithModel(ctx, target, upstreamModel),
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
		options.Token = func(tokenCtx context.Context) (string, error) {
			return gatewayprovider.ExecutionToken(tokenCtx, d.GeminiTokens, target)
		}
	}

	exchange, err := gemininative.GenerateImagesDetailed(ctx, request, options)
	diag.StatusCode = exchange.StatusCode
	diag.RequestID = exchange.RequestID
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
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", ctxErr.Error(), payload.Prompt, true)
			return diag
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			diag.Retryable = true
			diag.RawMessage = err.Error()
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", err.Error(), payload.Prompt, true)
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
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(http.StatusOK, semErr.Category, semErr.Reason, semErr.Message, payload.Prompt, false)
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

		classified := creative.ClassifyCreativeUpstreamFailure(status, "", "", diag.RawMessage, payload.Prompt, shouldFailoverGeminiHTTP(status))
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
				classified = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, "", "upstream_error", diag.RawMessage, payload.Prompt, false)
			}
		}
		diag.UserError = isUserInputErrorCode(classified.Code)
		diag.TerminalErr = classified
		return diag
	}

	diag.Outputs = exchange.Outputs
	diag.ModelVersion = exchange.ModelVersion
	if exchange.Usage != nil {
		diag.Usage = creative.CreativeTokenUsage{
			InputTokens:          max(exchange.Usage.InputTokens, 0),
			OutputTokens:         max(exchange.Usage.OutputTokens, 0),
			CacheReadTokens:      max(exchange.Usage.CacheReadInputTokens, 0),
			ImageInputTokens:     max(exchange.Usage.ImageInputTokens, 0),
			ImageOutputTokens:    max(exchange.Usage.ImageOutputTokens, 0),
			ImageCacheReadTokens: max(exchange.Usage.ImageCacheReadTokens, 0),
			HasUsage:             true,
		}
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
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
	upstreamModel string,
) attemptDiagnostics {
	var diag attemptDiagnostics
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

	body, endpoint, buildErr := BuildGrokRequest(run, payload, upstreamModel)
	if buildErr != nil {
		diag.UserError = true
		diag.TerminalErr = buildErr
		return diag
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
			diag.TerminalErr = preExchangeContextErr(ctx, tokenErr, payload.Prompt)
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
		"application/json",
		body,
		cliHeaders,
		gatewayprovider.BindExecutionHeadersWithModel(ctx, target, upstreamModel),
	)
	if reqErr != nil {
		diag.TerminalErr = creative.CreativeNonRetryableError("build grok media request: %v", reqErr)
		return diag
	}

	proxyURL := providerProxyURL(target)
	response := upstream.NewImageResponse(d.ImageLimits)
	protocolID := protocol.ProtocolImagesGenerations
	if endpoint == grok.GrokMediaEndpointImagesEdits {
		protocolID = protocol.ProtocolImagesEdits
	}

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
				return true, d.handleGrokHTTPError(ctx, target, resp, upstreamModel, payload.Prompt, &diag)
			}
			if d.GrokHealth != nil {
				d.GrokHealth.ObserveResponse(ctx, target.View(), resp.Header, resp.StatusCode, upstreamModel)
			}
			return false, nil
		},
		ImageResponse: response,
		ConsumeImage: func(doc *upstream.ImageDocument) error {
			diag.ServedImageQuality = grok.ServedImageQuality(doc.Body)
			outputs, err := consumeImageOutputs(ctx, doc, response, nil)
			diag.Outputs = outputs
			return err
		},
		TransformBody: func(data []byte) []byte { return data },
		CopyHeaders:   func(http.Header, http.Header) {},
	}

	result, execErr := (grok.MediaExecutor{}).Execute(
		ctx,
		upstream.AttemptInput{Protocol: protocolID, Body: body, ResponseModel: upstreamModel, Target: grokTarget},
		nil,
	)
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
			diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(0, "", "", execErr.Error(), payload.Prompt, true)
			return diag
		}
		diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, "", "", execErr.Error(), payload.Prompt, true)
		return diag
	}

	mediaBytes := result.MediaBody
	usage, hasUsage := wireopenai.ExtractOpenAIUsageFromJSONBytes(mediaBytes)
	if hasUsage {
		uncachedInput := max(usage.InputTokens-usage.CacheReadInputTokens-usage.CacheCreationInputTokens, 0)
		diag.Usage = creative.CreativeTokenUsage{
			InputTokens:          uncachedInput,
			OutputTokens:         max(usage.OutputTokens, 0),
			CacheReadTokens:      max(usage.CacheReadInputTokens, 0),
			ImageInputTokens:     max(usage.ImageInputTokens, 0),
			ImageOutputTokens:    max(usage.ImageOutputTokens, 0),
			ImageCacheReadTokens: max(usage.ImageCacheReadTokens, 0),
			HasUsage:             true,
		}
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
	diag *attemptDiagnostics,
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
func (d *Dependencies) applyPassthroughRule(platform string, upstreamStatus int, body []byte, diag *attemptDiagnostics) bool {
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

// normalizeAttemptTokenUsage converts an upstream.AttemptResult into disjoint
// uncached input/cache buckets and modality subsets for Creative Studio billing.
func normalizeAttemptTokenUsage(result upstream.AttemptResult, subtractCacheFromInput bool) creative.CreativeTokenUsage {
	if !result.HasUsage && !result.Usage.HasObservedTokens() && result.ImageInputTokens <= 0 && result.ImageCacheReadTokens <= 0 {
		return creative.CreativeTokenUsage{}
	}
	inputTokens := result.Usage.InputTokens
	if subtractCacheFromInput {
		inputTokens = max(inputTokens-result.Usage.CacheReadInputTokens-result.Usage.CacheCreationInputTokens, 0)
	}
	imageIn := max(result.ImageInputTokens, result.Usage.ImageInputTokens)
	imageCache := max(result.ImageCacheReadTokens, result.Usage.ImageCacheReadTokens)
	return creative.CreativeTokenUsage{
		InputTokens:          max(inputTokens, 0),
		OutputTokens:         max(result.Usage.OutputTokens, 0),
		CacheReadTokens:      max(result.Usage.CacheReadInputTokens, 0),
		ImageInputTokens:     max(imageIn, 0),
		ImageOutputTokens:    max(result.Usage.ImageOutputTokens, 0),
		ImageCacheReadTokens: max(imageCache, 0),
		HasUsage:             true,
	}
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
func (diag *attemptDiagnostics) resultFailure(err error, response *upstream.ImageResponse) bool {
	failure, ok := errors.AsType[*upstream.ImageFailure](err)
	if !ok {
		return false
	}
	diag.ObservedStatus = response.HTTPStatus
	diag.StatusCode = http.StatusBadGateway
	diag.RawMessage = failure.Message
	diag.ErrorCode = failure.Code
	diag.Detail = response.Detail(failure.Stage)
	diag.TerminalErr = creative.ClassifyCreativeUpstreamFailure(diag.StatusCode, failure.Code, "upstream_error", failure.Message, "", false)
	return true
}

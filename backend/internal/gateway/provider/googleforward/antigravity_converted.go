package googleforward

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	googlewire "github.com/TokenFlux/TokenRouter/internal/protocol/google"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// antigravity_converted.go executes protocol-agnostic IR request conversion
// from Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions
// (including Cursor input-shaped Chat requests) onto Antigravity OAuth
// v1internal upstreams behind UseIRConversion. Instead of splitting OpenAI
// compatibility by model-name prefix while routing Messages through a separate
// Claude transformer, one convert.Exchange translates the inbound payload into
// Gemini GenerateContent JSON parameterized by gatewayprovider.ConversionDialect
// and scoped session.GeminiToolCalls.CallMemory, then applies Antigravity's
// wire identity patch, CleanGeminiRequest schema pass, and WrapV1InternalRequest
// envelope.
//
// Client validation, unsupported reasoning effort, non-OAuth provider types,
// and model-whitelist rejections commit a client-protocol error response
// (promoting to an untimed terminal SSE error when CommittedSSE is true) and
// return MODEL_CAPABILITY_UNSUPPORTED so outer attempt loops skip scheduler
// score penalties. Upstream HTTP failures preserve Messages prompt-too-long
// typed group fallback, Google project-configuration same-provider retryability,
// OAuth HTTP 401 credential-rejection failover metadata, and sticky-session
// cache-billing propagation while Executor dispatches response adaptation by
// client protocol.

// ForwardConverted converts one Anthropic Messages, OpenAI Responses, or OpenAI
// Chat Completions request into a selected Antigravity OAuth v1internal attempt
// via convert.Exchange and executes upstream streaming adaptation.
//
// Inbound JSON syntax errors, blank model names, "ultra" reasoning effort,
// non-OAuth targets, whitelist denials, and IR capability rejections write a
// client-protocol HTTP 400 or 403 error (or an untimed terminal SSE frame when
// CommittedSSE is true) and return MODEL_CAPABILITY_UNSUPPORTED so provider
// health scores stay unaffected. Thinking-qualified final model selection
// precedes whitelist and attribute lookup, CallMemory binds per
// (APIKeyID, ProviderID, mappedModel), and upstream HTTP errors preserve
// sticky failover, prompt-length fallback, and OAuth credential diagnostics.
// @project-doc docs/interfaces/antigravity_upstream.md#antigravity_native_execution
func (s *Antigravity) ForwardConverted(
	ctx context.Context,
	output Output,
	targetProvider *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	body []byte,
	isStickySession bool,
) (*forwardcore.MessagesResult, error) {
	switch source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions:
	default:
		return nil, fmt.Errorf("unsupported antigravity converted source protocol %q", source)
	}

	ctx = requeststate.WithClientProtocol(ctx, source)
	c := &attempt{Output: output}
	c.Images = 0
	startTime := time.Now()

	if targetProvider == nil ||
		targetProvider.Record.Platform != capability.PlatformAntigravity ||
		targetProvider.Record.Type != capability.ProviderTypeOAuth {
		const msg = "native OAuth provider required for antigravity compatibility mode"
		s.writeAntigravityConvertedClientError(c, source, "", http.StatusBadRequest, "invalid_request_error", "", msg)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", msg)
	}

	if source == protocol.ProtocolOpenAIResponses {
		// Normalize legacy Responses messages payloads losslessly via jsontext so
		// mixed client inputs preserve 64-bit integers and unknown extensions.
		normalizedBody, normalized, err := gatewayprovider.NormalizeOpenAIResponsesLegacyIngressIR(body)
		if err != nil {
			const msg = "Failed to parse request body"
			s.writeAntigravityConvertedClientError(c, source, "", http.StatusBadRequest, "invalid_request_error", "", msg)
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", msg).WithCause(err)
		}
		if normalized {
			body = normalizedBody
		}
	}

	originalModel, ok := inspectConvertedGeminiClientModel(body)
	if !ok {
		const msg = "Failed to parse request body"
		s.writeAntigravityConvertedClientError(c, source, "", http.StatusBadRequest, "invalid_request_error", "", msg)
		parseErr := fmt.Errorf("parse %s request: invalid JSON object", source)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", msg).WithCause(parseErr)
	}
	if strings.TrimSpace(originalModel) == "" {
		const msg = "model is required"
		s.writeAntigravityConvertedClientError(c, source, "", http.StatusBadRequest, "invalid_request_error", "", msg)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", msg)
	}

	if err := requeststate.ValidateOpenAIReasoningEffort(body, originalModel); err != nil {
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}

	// Derive thinking and routing effort from the inbound request before
	// FinalAntigravityModel so -thinking suffixes, effort_model_mapping, and
	// whitelist checks evaluate the same final model variant.
	reqState := gatewayprovider.ModelRequestState(body)
	thinkingEnabled := reqState.Thinking != nil && *reqState.Thinking
	modelCtx := requeststate.WithThinkingEnabled(ctx, thinkingEnabled)
	if requeststate.RoutingReasoningEffortFromContext(modelCtx) == "" {
		if extractedEffort := requeststate.ExtractRoutingReasoningEffort(body, source); extractedEffort != "" {
			modelCtx = requeststate.WithRoutingReasoningEffort(modelCtx, extractedEffort)
		}
	}

	mappedModel := gatewayprovider.ExecutionModelPolicy(targetProvider).FinalAntigravityModel(modelCtx, originalModel)
	if mappedModel == "" {
		c.FeatureDenied()
		msg := fmt.Sprintf("model %s not in whitelist", originalModel)
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusForbidden, "permission_error", "", msg)
		return nil, apperror.Forbidden("MODEL_CAPABILITY_UNSUPPORTED", msg)
	}

	if s.Tokens == nil {
		const msg = "Antigravity token provider not configured"
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadGateway, "api_error", "", msg)
		return nil, errors.New("antigravity token provider not configured")
	}
	accessToken, err := gatewayprovider.ExecutionToken(modelCtx, s.Tokens, targetProvider)
	if err != nil {
		return nil, &forwardcore.UpstreamFailoverError{
			StatusCode:   http.StatusBadGateway,
			ResponseBody: []byte(`{"error":{"type":"authentication_error","message":"Failed to get upstream access token"},"type":"error"}`),
		}
	}

	projectID, err := resolveAntigravityProjectID(targetProvider)
	if err != nil {
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return nil, err
	}

	attributes, err := gatewayprovider.ResolveModelAttributes(modelCtx, targetProvider, mappedModel, s.Attributes, "gemini_generate_content")
	if err != nil {
		return nil, err
	}
	baseAttrs := attributes
	targetProvider.Capabilities = &baseAttrs

	adjusted := attributes.ForRequest(reqState)
	dialect := gatewayprovider.ConversionDialect(modelCtx, targetProvider, adjusted, protocol.ProtocolGeminiGenerateContent)
	if !dialect.StripEffort && gatewayprovider.ExecutionModelPolicy(targetProvider).ShouldStripWireEffort(modelCtx, originalModel) {
		dialect.StripEffort = true
	}

	toolScope := session.GeminiToolScope{
		APIKeyID:   c.APIKeyID(),
		ProviderID: targetProvider.Record.ID,
		Model:      mappedModel,
	}

	exchange, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   source,
			Upstream: protocol.ProtocolGeminiGenerateContent,
			Dialect:  dialect,
		},
		ClientModel: originalModel,
		Runtime:     convert.DefaultRuntime(),
		Calls:       s.CallMemory(toolScope),
	})
	if err != nil {
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("convert %s to antigravity gemini: %w", source, err))
	}

	rawGeminiBody, err := exchange.UpstreamRequest()
	if err != nil {
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("encode converted antigravity request: %w", err))
	}

	geminiBody, wrappedBody, err := prepareAntigravityWireBody(projectID, mappedModel, rawGeminiBody)
	if err != nil {
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		if errors.Is(err, antigravity.ErrProjectIDRequired) {
			return nil, err
		}
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}

	info := exchange.Info()
	clientStream := info.Stream
	prefix := logPrefix(c.GetHeader("session_id"), targetProvider.Record.Name)
	proxyURL := antigravityCompatProxyURL(targetProvider)

	retry, params := s.antigravityRetryAdapter(antigravityRetryLoopParams{
		ctx:             modelCtx,
		prefix:          prefix,
		provider:        targetProvider,
		proxyURL:        proxyURL,
		accessToken:     accessToken,
		action:          "streamGenerateContent",
		body:            wrappedBody,
		c:               c,
		httpUpstream:    s.Transport,
		providerRepo:    s.Store,
		handleError:     s.handleUpstreamError,
		requestedModel:  originalModel,
		isStickySession: isStickySession,
		groupID:         0,
		sessionHash:     "",
	})

	respOpts := s.antigravityConvertedResponseOptions(c, source, originalModel)
	target := &antigravity.Target{
		ProviderID:   targetProvider.Record.ID,
		Model:        mappedModel,
		Mode:         antigravityResponseModeForSource(source),
		StartedAt:    startTime,
		IncludeUsage: info.IncludeUsage,
		Response:     respOpts,
		Enter:        s.Enter,
		Exchange: func(context.Context) (*http.Response, error) {
			res, loopErr := retry.AntigravityRetryLoop(params)
			if loopErr != nil {
				return nil, s.handleAntigravityConvertedTransportError(c, source, originalModel, loopErr)
			}
			return res.Resp, nil
		},
		BeforeResponse: func(respCtx context.Context, resp *http.Response) (bool, error) {
			if resp.StatusCode < http.StatusBadRequest {
				return false, nil
			}
			return true, s.handleAntigravityConvertedHTTPError(
				respCtx,
				c,
				targetProvider,
				source,
				originalModel,
				prefix,
				isStickySession,
				resp,
			)
		},
		OutputError: func(outErr error) {
			kind := "stream_collect_error"
			if clientStream {
				kind = "stream_error"
			}
			logging.LegacyPrintf("service.antigravity_gateway", "%s status=%s error=%v", prefix, kind, outErr)
		},
	}

	result, executeErr := (antigravity.Executor{}).Execute(modelCtx, upstream.AttemptInput{
		Protocol:      source,
		Body:          wrappedBody,
		ResponseModel: originalModel,
		Stream:        clientStream,
		Target:        target,
	}, c.Sink())
	if executeErr != nil {
		// Pre-semantic failover errors never return partial completion metadata so
		// outer failover settles usage once on the winning provider attempt.
		if _, isFailover := errors.AsType[*forwardcore.UpstreamFailoverError](executeErr); isFailover {
			return nil, executeErr
		}
		if !result.HasUsage && !result.Served {
			return nil, executeErr
		}
	}

	reasoningEffort := extractConvertedGeminiEffort(source, dialect.StripEffort, info.Effort, body, mappedModel, originalModel)
	imageInputSize := s.extractImageInputSize(geminiBody)
	imageSize := media.NormalizeImageSizeTier(imageInputSize)
	imageCount := max(c.imageCount(originalModel, mappedModel), result.ObservedImages)

	return &forwardcore.MessagesResult{
		RequestID:             result.RequestID,
		UpstreamHeaders:       result.UpstreamHeaders,
		UpstreamResponseModel: result.UpstreamResponseModel,
		Usage:                 result.Usage,
		Model:                 originalModel,
		UpstreamModel:         mappedModel,
		Stream:                clientStream,
		Duration:              result.Duration,
		Timings:               result.Timings,
		ReasoningEffort:       reasoningEffort,
		ImageCount:            imageCount,
		ImageSize:             imageSize,
		ImageInputSize:        imageInputSize,
		ClientDisconnect:      result.ClientDisconnect,
	}, executeErr
}

// prepareAntigravityWireBody runs Antigravity's wire-level identity injection,
// best-effort schema cleanup, and v1internal project/model wrapping on
// codec/generatecontent output bytes. Returning both the unwrapped Gemini body
// and wrapped envelope preserves image-input size inspection before transport.
func prepareAntigravityWireBody(projectID, mappedModel string, rawGeminiBody []byte) ([]byte, []byte, error) {
	geminiBody, err := antigravity.InjectIdentityPatchToGeminiRequest(rawGeminiBody)
	if err != nil {
		return nil, nil, fmt.Errorf("inject antigravity identity patch: %w", err)
	}
	// Accept wire schema cleanup when it succeeds; a cleanup error leaves the
	// already-cleaned codec/generatecontent schema intact for wrapping.
	if cleaned, cleanErr := antigravity.CleanGeminiRequest(geminiBody); cleanErr == nil {
		geminiBody = cleaned
	}
	wrappedBody, err := antigravity.WrapV1InternalRequest(projectID, mappedModel, geminiBody)
	if err != nil {
		return nil, nil, err
	}
	return geminiBody, wrappedBody, nil
}

// antigravityResponseModeForSource maps source onto the Antigravity Executor
// response representation for Messages, Responses, or Chat Completions output.
func antigravityResponseModeForSource(source protocol.ProtocolID) antigravity.ResponseMode {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return antigravity.ModeClaudeResponse
	case protocol.ProtocolOpenAIResponses:
		return antigravity.ModeResponsesResponse
	default:
		return antigravity.ModeChatResponse
	}
}

// antigravityConvertedResponseOptions builds ResponseOptions for c while routing
// stream and collection presentation errors through writeAntigravityConvertedClientError
// so pre-committed SSE streams receive protocol-specific terminal events.
func (s *Antigravity) antigravityConvertedResponseOptions(
	c *attempt,
	source protocol.ProtocolID,
	originalModel string,
) antigravity.ResponseOptions {
	opts := s.antigravityResponseAdapter(c).Options
	opts.ClaudeError = func(status int, kind, message string) error {
		s.writeAntigravityConvertedClientError(c, source, originalModel, status, kind, "", message)
		return fmt.Errorf("%s", message)
	}
	opts.CompatError = func(status int, kind, message string) error {
		s.writeAntigravityConvertedClientError(c, source, originalModel, status, kind, "", message)
		return errors.New(message)
	}
	return opts
}

// handleAntigravityConvertedTransportError translates retry-loop provider-switch
// signals into UpstreamFailoverError with sticky cache-billing propagation and
// renders client-disconnected or exhausted-upstream errors in source's format.
func (s *Antigravity) handleAntigravityConvertedTransportError(
	c *attempt,
	source protocol.ProtocolID,
	originalModel string,
	err error,
) error {
	// Translate the platform provider-switch signal into UpstreamFailoverError so
	// the outer selection loop receives the sticky cache-billing hint.
	if switchErr, ok := antigravity.IsAntigravityProviderSwitchError(err); ok {
		return &forwardcore.UpstreamFailoverError{
			StatusCode:        http.StatusServiceUnavailable,
			ForceCacheBilling: switchErr.IsStickySession,
		}
	}
	if c.RequestContext().Err() != nil {
		const msg = "Client disconnected before upstream response"
		s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadGateway, "client_disconnected", "", msg)
		return errors.New("client disconnected before upstream response")
	}
	const msg = "Upstream request failed after retries"
	s.writeAntigravityConvertedClientError(c, source, originalModel, http.StatusBadGateway, "upstream_error", "", msg)
	return errors.New("upstream request failed after retries")
}

// handleAntigravityConvertedHTTPError classifies an HTTP >= 400 Antigravity
// response across Anthropic Messages, OpenAI Responses, and OpenAI Chat
// Completions. Messages prompt-length HTTP 400 returns a typed
// PromptTooLongError before health observation, Google project-configuration
// HTTP 400 requests retryable failover, OpenAI HTTP 401 attaches credential
// rejection metadata, and terminal errors render in source's client format.
func (s *Antigravity) handleAntigravityConvertedHTTPError(
	ctx context.Context,
	c *attempt,
	targetProvider *gatewayprovider.ExecutionProvider,
	source protocol.ProtocolID,
	originalModel, prefix string,
	isStickySession bool,
	resp *http.Response,
) error {
	respBody := s.readUpstreamErrorBody(resp)
	requestID := resp.Header.Get("x-request-id")
	upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(googlewire.ExtractPlatformMessage(respBody)))
	upstreamDetail := s.getUpstreamErrorDetail(respBody)

	// Return typed prompt-length evidence ahead of ordinary health handling on
	// Messages attempts so textattempt can switch to a configured fallback group.
	if source == protocol.ProtocolAnthropicMessages &&
		resp.StatusCode == http.StatusBadRequest &&
		antigravity.IsPromptTooLongError(respBody) {
		logBody, maxBytes := s.getLogConfig()
		if logBody {
			logging.LegacyPrintf(
				"service.antigravity_gateway",
				"%s status=400 prompt_too_long=true upstream_message=%q request_id=%s body=%s",
				prefix,
				upstreamMsg,
				requestID,
				logredact.TruncateLine(respBody, maxBytes),
			)
		}
		c.Observe(ops.OpsUpstreamErrorEvent{
			Platform:           targetProvider.Record.Platform,
			ProviderID:         targetProvider.Record.ID,
			ProviderName:       targetProvider.Record.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestID,
			Kind:               "prompt_too_long",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		return &antigravity.PromptTooLongError{
			StatusCode: resp.StatusCode,
			RequestID:  requestID,
			Body:       respBody,
		}
	}

	s.handleUpstreamError(ctx, prefix, targetProvider, resp.StatusCode, resp.Header, respBody, originalModel, 0, "", isStickySession)

	// Recognized Google project-configuration HTTP 400 errors request replayable
	// failover after health observation so the outer loop can retry or switch.
	if resp.StatusCode == http.StatusBadRequest && upstream.IsGoogleProjectConfigError(strings.ToLower(upstreamMsg)) {
		logging.LegacyPrintf(
			"gateway.antigravity",
			"%s status=400 google_config_error failover=true upstream_message=%q provider=%d",
			prefix,
			upstreamMsg,
			targetProvider.Record.ID,
		)
		c.Observe(ops.OpsUpstreamErrorEvent{
			Platform:           targetProvider.Record.Platform,
			ProviderID:         targetProvider.Record.ID,
			ProviderName:       targetProvider.Record.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestID,
			Kind:               "failover",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		return &forwardcore.UpstreamFailoverError{
			StatusCode:              resp.StatusCode,
			ResponseBody:            respBody,
			ResponseHeaders:         resp.Header.Clone(),
			RetryableOnSameProvider: true,
		}
	}

	if s.shouldFailoverUpstreamError(resp.StatusCode) {
		event := ops.OpsUpstreamErrorEvent{
			Platform:           targetProvider.Record.Platform,
			ProviderID:         targetProvider.Record.ID,
			ProviderName:       targetProvider.Record.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestID,
			Kind:               "failover",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		}
		if resp.StatusCode == http.StatusUnauthorized && source != protocol.ProtocolAnthropicMessages {
			event.Stage = string(forwardcore.GatewayFailureStageProviderAuth)
			event.Scope = string(forwardcore.GatewayFailureScopeProvider)
			event.Reason = string(forwardcore.AntigravityCredentialRejectedReason)
			c.Observe(event)
			return antigravityCredentialRejectedError(resp, respBody)
		}
		c.Observe(event)
		return &forwardcore.UpstreamFailoverError{
			StatusCode:      resp.StatusCode,
			ResponseBody:    respBody,
			ResponseHeaders: resp.Header.Clone(),
		}
	}

	// Deliver untimed protocol-specific terminal SSE frames (including Messages
	// event: error and Responses response.failed) when keepalive already committed SSE.
	if convOut, ok := c.Output.(ConvertedOutput); ok && convOut.CommittedSSE() {
		c.SetError(resp.StatusCode, upstreamMsg, upstreamDetail)
		c.Observe(ops.OpsUpstreamErrorEvent{
			Platform:           targetProvider.Record.Platform,
			ProviderID:         targetProvider.Record.ID,
			ProviderName:       targetProvider.Record.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestID,
			Kind:               "http_error",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		mappedStatus := forwardcore.MapStatus(resp.StatusCode)
		errType := "upstream_error"
		defaultMsg := "Upstream request failed"
		if resp.StatusCode == http.StatusBadRequest {
			mappedStatus = http.StatusBadRequest
			errType = "invalid_request_error"
			if source == protocol.ProtocolAnthropicMessages {
				defaultMsg = "Invalid request"
			}
		}
		clientMsg := antigravity.GetPassthroughOrDefault(upstreamMsg, defaultMsg)
		convOut.WriteLocalTerminalError(source, originalModel, mappedStatus, errType, "", clientMsg)
		if upstreamMsg == "" {
			return fmt.Errorf("upstream error: %d", resp.StatusCode)
		}
		return fmt.Errorf("upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
	}

	if source == protocol.ProtocolAnthropicMessages {
		return c.MappedClaudeError(targetProvider, resp.StatusCode, requestID, respBody)
	}
	return c.MappedAntigravityCompatError(targetProvider, resp.StatusCode, requestID, respBody)
}

// writeAntigravityConvertedClientError presents a client-protocol error via
// ConvertedOutput when available, promoting to an untimed terminal SSE error
// when CommittedSSE is true, and falls back to c's legacy error methods on
// custom test Output mocks.
func (s *Antigravity) writeAntigravityConvertedClientError(
	c *attempt,
	source protocol.ProtocolID,
	originalModel string,
	status int,
	errType, code, message string,
) {
	if convOut, ok := c.Output.(ConvertedOutput); ok {
		convOut.WriteConvertedError(source, originalModel, status, errType, code, message)
		return
	}
	// Discard companion presentation errors on custom Output test doubles because
	// callers construct and return their own typed capability or upstream error.
	if source == protocol.ProtocolAnthropicMessages {
		_ = c.ClaudeError(status, errType, message)
		return
	}
	_ = c.AntigravityCompatError(status, errType, message)
}

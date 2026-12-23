package responses

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/compact"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// passthrough.go prepares and forwards Responses payloads with provider policy
// and bounded recovery before output.
// Responses passthrough can retain unknown payload fields while still applying
// selected-provider model, OAuth identity, client-tool, and image policy.
// Initial model replacement changes the image-intent evidence, and the retained
// canonical body lets later image checks distinguish prelude intent from the
// prepared request. Codex preparation rereads stream mode after its OAuth
// normalization.
//
// HTTP failures are captured and closed before provider-local rejected-field,
// agent-task, or Compact recovery selects another exchange. Reader Compact
// signals delegate adopted-body cleanup to their recovery callback; other read
// failures close the response before final presentation. The HTTP output sink
// owns turn-state header provenance, response ownership publishes once before
// client output exposes response.id, and usage snapshots follow completed
// reading. Image observations attach image billing identity to the final result.

// PassthroughInput carries prepared bytes, retained image intent, and response observations for one attempt.
type PassthroughInput struct {
	Target       *gatewayprovider.ExecutionProvider // selected target retained for raw compatibility policy
	Profile      gatewayprovider.MessagesProfile    // endpoint capabilities captured at dispatch
	Compact      bool                               // client requests legacy Compact
	LiteHeader   bool                               // Responses Lite requested by header
	ImageAllowed bool                               // admitted group permits hosted image generation

	// Body is the prepared exchange payload; CanonicalImageIntentBody retains
	// prelude image-intent evidence. ImageIntentInvalidated tells ImageIntent
	// whether later edits require consulting prepared bytes again.
	Body, CanonicalImageIntentBody []byte
	Model                          string // incoming response model identity
	// ImageIntentInvalidated records prior image evidence changes; the runner also
	// sets it when initial provider model replacement changes the prepared
	// request.
	ImageIntentInvalidated bool
	ReasoningEffort        *string   // previously recorded effective effort
	Stream                 bool      // incoming streaming mode choice
	StartedAt              time.Time // request arrival timestamp
	// SanitizedToolSchemasPlatform, SanitizedReasoningReplay, and SanitizedInputItemIDs
	// forward prelude completion state so compatibility normalization avoids repeating
	// multi-megabyte scans when input and tool schemas remain unchanged.
	SanitizedToolSchemasPlatform string // platform whose tool schemas were sanitized
	SanitizedReasoningReplay     bool   // reasoning.content replay already sanitized
	SanitizedInputItemIDs        bool   // input item IDs already sanitized
}

// RunPassthrough prepares raw Responses bytes and reads the selected provider's
// passthrough output. Provider model mapping uses a byte patch, Codex input
// follows identity and instruction rules, and client-tool lowering retains
// response restoration state. For Codex preparation, stream mode is reread
// after OAuth normalization.
//
// Rejected-field, agent-task, and Compact recovery use separate state after
// captured HTTP bodies are closed. An adopted reader Compact repair closes its
// rejected response through the installed callback before replay. Turn-state
// provenance is observed at successful headers, while ownership and usage
// snapshots follow successful reading. The result keeps the incoming response
// model; UpstreamModel records initial mapping or Compact replacement and can
// remain empty, and observed images supply the image billing fields. Compact
// recovery reapplies instruction preparation for the replacement model before
// sending it, including when the first model did not require a default prompt.
func RunPassthrough(ctx context.Context, in PassthroughInput, p PassthroughPorts) (*gatewayexecution.Observation, error) {
	profile := in.Profile
	body, canonicalImageIntentBody, reqModel := in.Body, in.CanonicalImageIntentBody, in.Model
	attemptImageIntentInvalidated, reasoningEffort, reqStream, startTime := in.ImageIntentInvalidated, in.ReasoningEffort, in.Stream, in.StartedAt
	skipSchemasPlatform := in.SanitizedToolSchemasPlatform
	skipReasoningReplay := in.SanitizedReasoningReplay
	skipInputItemIDs := in.SanitizedInputItemIDs
	prepareRecorded := false
	defer func() {
		if !prepareRecorded && !startTime.IsZero() {
			timing.ObserveProviderPrepare(ctx, time.Since(startTime))
		}
	}()
	requestedModel := reqModel
	upstreamPassthroughModel := ""
	responsesLite := profile.OpenAI && (in.LiteHeader || modelinput.ImageIntent().IsOpenAIResponsesLiteWebSocketPayload(body))
	defaultInstructions := ""
	prepareInstructions := func(body []byte, model string) ([]byte, error) {
		// An existing gateway prompt belongs to the previous model. Replace only
		// that segment, then reuse the prepared body on same-model retries.
		if defaultInstructions != "" {
			updated, err := openai.RefreshCodexDefaultInstructions(body, defaultInstructions, model)
			if err != nil {
				return nil, fmt.Errorf("refresh Compact default instructions: %w", err)
			}
			return updated, nil
		}
		if rejectReason := openai.DetectOpenAIPassthroughInstructionsRejectReason(model, body); rejectReason != "" {
			p.RejectInstructions(ctx, reqModel, rejectReason, body)
			return nil, fmt.Errorf("openai passthrough rejected before upstream: %s", rejectReason)
		}
		// Lite clients can send their instructions as developer input. Synthesize
		// only when both that input and the top-level field are absent, and retain
		// the generated text for possible Compact recovery.
		if openai.IsOpenAICodexModel(model) && !wirejson.ParseView(body).Get("instructions").Exists() &&
			(!responsesLite || !openai.HasResponsesLiteDeveloperInstructions(body)) {
			defaultInstructions = openai.DefaultCodexSynthInstructions(model)
			nextBody, setErr := sjson.SetBytes(body, "instructions", defaultInstructions)
			if setErr != nil {
				return nil, fmt.Errorf("set passthrough codex instructions: %w", setErr)
			}
			return nextBody, nil
		}
		return body, nil
	}

	// Patch the model field in raw bytes so large bodies and unknown extension
	// fields retain their existing JSON representation through provider mapping.
	instructionModel := p.ForwardModel(reqModel, in.Compact)
	if instructionModel == "" {
		instructionModel = reqModel
	}
	if instructionModel != reqModel {
		nextBody, setErr := sjson.SetBytes(body, "model", instructionModel)
		if setErr != nil {
			return nil, fmt.Errorf("set passthrough model: %w", setErr)
		}
		body = nextBody
		upstreamPassthroughModel = instructionModel
		attemptImageIntentInvalidated = true
	}

	if profile.UsesCodex {
		preparedBody, instructionErr := prepareInstructions(body, instructionModel)
		if instructionErr != nil {
			return nil, instructionErr
		}
		body = preparedBody

		// Apply Codex body compatibility before reading its stream flag and scoping
		// metadata, so subsequent request identity handling uses the adopted OAuth
		// representation.
		normalizedBody, normalized, err := openai.NormalizeOpenAIPassthroughOAuthBody(body, in.Compact)
		if err != nil {
			return nil, err
		}
		if normalized {
			body = normalizedBody
			// OAuth normalization can move prompt arrays (including additional_tools)
			// into input or wrap scalar input into an array, so all input-dependent
			// prelude checks must run again on the transformed payload.
			skipSchemasPlatform = ""
			skipReasoningReplay = false
			skipInputItemIDs = false
		}
		reqStream = wirejson.ParseView(body).Get("stream").Bool()

		// Namespace raw metadata before deriving the fingerprint; header construction
		// later consumes the staged IDs for the same selected provider attempt.
		body, err = p.ApplyCodexIdentity(body, in.Compact)
		if err != nil {
			return nil, err
		}
	}
	// Responses compatibility runs after credential-specific identity preparation;
	// reserved names are then aliased for OAuth-like credentials with reverse
	// names retained for output restoration.
	if profile.OpenAI {
		normalizedBody, normalized, normalizeErr := compat.NormalizeOpenAIResponsesCompatibilityBodyWithOptions(body, gatewayprovider.ExecutionProtocolRecord(in.Target), responsesLite, compat.ResponsesCompatibilitySkipOptions{
			SkipReasoningContentReplay: skipReasoningReplay,
			SkipInputItemIDs:           skipInputItemIDs,
			SkipToolSchemasPlatform:    skipSchemasPlatform,
		})
		if normalizeErr != nil {
			return nil, fmt.Errorf("normalize passthrough Responses compatibility: %w", normalizeErr)
		}
		if normalized {
			body = normalizedBody
		}
		if profile.OAuthLike {
			aliasedBody, reverse, aliased, aliasErr := openai.AliasOpenAIOAuthReservedToolNamesBody(body)
			if aliasErr != nil {
				return nil, aliasErr
			}
			p.MergeToolNames(reverse)
			if aliased {
				body = aliasedBody
			}
		}
	}

	// Lower client tools for non-Compact API Key passthrough before exchange,
	// retaining request-local mappings so response wrappers can restore the
	// caller's tool representation.
	if profile.OpenAI && profile.APIKey && !in.Compact {
		adaptModel := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
		if adaptModel == "" {
			adaptModel = reqModel
		}
		adapted, err := p.AdaptClientTools(ctx, adaptModel, body)
		if err != nil {
			return nil, err
		}
		body = adapted
	}

	// Clean empty base64 image placeholders after client-tool preparation so late
	// byte cleanup does not bypass model mapping or response restoration state.
	sanitizedBody, sanitized, err := openai.SanitizeEmptyBase64InputImagesInOpenAIBody(body)
	if err != nil {
		return nil, err
	}
	if sanitized {
		body = sanitizedBody
	}
	// Earlier OAuth/API key normalization can remove parallel_tool_calls on requests
	// without tools. Restore false here for Responses Lite.
	if in.LiteHeader {
		liteBody, liteChanged, liteErr := compat.NormalizeResponsesLiteForProvider(in.Target.View(), body)
		if liteErr != nil {
			return nil, liteErr
		}
		if liteChanged {
			body = liteBody
		}
	}

	policyModel := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
	if policyModel == "" {
		policyModel = reqModel
	}
	attributes, attributeErr := p.ModelAttributes(ctx, policyModel)
	if attributeErr != nil {
		return nil, attributeErr
	}
	updatedBody, policyErr := p.ApplyFastPass(ctx, policyModel, body)
	if policyErr != nil {
		return nil, policyErr
	}
	body = updatedBody

	// Broad intent includes retained image evidence for state and billing;
	// explicit intent checks the prepared request and selected model before the
	// group permission decision.
	imageIntent := p.ImageIntent(reqModel, canonicalImageIntentBody, policyModel, body, attemptImageIntentInvalidated) || attributes.Attributes.OutputOnly("image")
	explicitImageIntent := attributes.Attributes.OutputOnly("image") || modelinput.ImageIntent().IsExplicitImageGenerationIntent(gatewayimage.OpenAIResponsesEndpoint, policyModel, body)
	if explicitImageIntent && !in.ImageAllowed {
		p.RejectImages()
		return nil, errors.New("image generation disabled for group")
	}
	imageBillingModel := ""
	imageSizeTier := ""
	imageInputSize := ""
	if imageIntent {
		var imageCfgErr error
		imageCfg, imageCfgErr := p.ImageBilling(body)
		if imageCfgErr != nil {
			return nil, imageCfgErr
		}
		imageBillingModel = imageCfg.Model
		imageSizeTier = imageCfg.SizeTier
		imageInputSize = imageCfg.InputSize
	}

	if !in.Compact {
		// Unpack matching trc1 encrypted_content or strip cross-account and
		// foreign envelopes after store=false compatibility checks so retained
		// reasoning summaries survive OpenAI API Key normalization intact.
		rewritten, prepErr := p.PrepareNativeResponsesReplay(ctx, policyModel, body)
		if prepErr != nil {
			return nil, prepErr
		}
		body = rewritten
	}

	logging.LegacyPrintf(
		"service.openai_gateway",
		"[OpenAI auto passthrough] Selected automatic passthrough: provider=%d name=%s type=%s model=%s stream=%v",
		profile.ID,
		profile.Name,
		profile.Type,
		reqModel,
		reqStream,
	)
	if reqStream {
		p.WarnTimeoutHeaders(ctx)
	}

	token, err := p.AccessToken(ctx)
	if err != nil {
		return nil, err
	}

	agentTaskRecoveryTried := false
	compactModelFallbackRetried := false
	rejectedFieldRetryState := p.StartPassthrough(body)
	var resp *http.Response
	var usage *wire.ForwardUsage
	var usageState protocol.UsageState

	responseID := ""
	imageCount := 0
	imageFrameCount := 0
	var deliveryErr error
	var imageOutputSizes []string
	for {
		// Every Compact recovery reenters this loop. Apply the replacement model's
		// instruction rules once, even if the first model left the field absent.
		if profile.UsesCodex && compactModelFallbackRetried && instructionModel != upstreamPassthroughModel {
			retryBody, instructionErr := prepareInstructions(body, upstreamPassthroughModel)
			if instructionErr != nil {
				return nil, instructionErr
			}
			body = retryBody
			instructionModel = upstreamPassthroughModel
		}
		actualModel := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
		if actualModel == "" {
			actualModel = reqModel
		}
		p.UpstreamModelObserved(actualModel)
		upstreamCtx, releaseUpstreamCtx := transport.DetachUpstreamContext(ctx)
		upstreamReq, buildErr := p.BuildPass(upstreamCtx, body, token)
		releaseUpstreamCtx()
		if buildErr != nil {
			return nil, buildErr
		}

		if !prepareRecorded && !startTime.IsZero() {
			prepareRecorded = true
			timing.ObserveProviderPrepare(ctx, time.Since(startTime))
		}
		resp, err = p.DispatchResponses(ctx, upstreamReq, true)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			// Capture failure evidence and close its network body before recovery; a
			// replay reader keeps the same bytes available for later policy and final
			// error presentation.
			probeBody := captureErrorBody(resp, p)
			if retryBody, reason, changed, retryErr := openai.NormalizeOpenAIResponsesRejectedFieldRetryBody(resp.StatusCode, body, probeBody); retryErr != nil {
				return nil, fmt.Errorf("normalize passthrough rejected Responses field retry body: %w", retryErr)
			} else if changed && rejectedFieldRetryState.Allow(retryBody) {
				body = retryBody
				logging.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying passthrough request after %s (provider: %s)", reason, profile.Name)
				continue
			}
			// Spend the separate agent-task budget before replay so repeated task
			// rejection can proceed to Compact or final failure handling on a later
			// response.
			if retry, err := recoverAgentTask(ctx, p, resp.StatusCode, probeBody, agentTaskRecoveryTried); err != nil {
				return nil, err
			} else if retry {
				agentTaskRecoveryTried = true
				continue
			}

			upstreamMsg := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(probeBody)))
			// A captured Compact HTTP failure can replace the body and vendor model
			// once; record the adopted model before restarting exchange with the spent-
			// budget flag.
			if retryBody, fallbackModel, retry := p.CompactRetry(requestedModel, body, resp.StatusCode, upstreamMsg, probeBody, compactModelFallbackRetried); retry && upstream.TakeRepair(ctx, upstream.RepairCompact) {
				p.CompactObserved(resp, probeBody, upstreamMsg)
				fromModel := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("model").String()))
				body = retryBody
				upstreamPassthroughModel = fallbackModel
				compactModelFallbackRetried = true
				p.UpstreamModelObserved(fallbackModel)
				logging.LegacyPrintf(
					"service.openai_gateway",
					"[OpenAI passthrough] Retrying explicit compact request once with fallback model (provider: %s, from: %s, to: %s, upstream_code: %s)",
					profile.Name, fromModel, fallbackModel, upstream.ExtractErrorCode(probeBody),
				)
				continue
			}

			// Check capacity and transient API key failures before committing passthrough output
			// so the outer handler can select another provider.
			// Reuse the body already read for recovery checks.
			return nil, p.PassthroughFailure(ctx, resp, body, probeBody)
		}

		boundResponseID := ""
		bindResponseOnce := func(id string) {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" || trimmed == boundResponseID {
				return
			}
			boundResponseID = trimmed
			p.BindOwner(ctx, trimmed)
		}
		responseOpts := p.ResponseOptions(ctx, resp)
		streaming := reqStream && !upstream.JSONResponse(resp)
		if streaming {
			responseOpts.OnResponseID = observeResponseID(responseOpts.OnResponseID, bindResponseOnce)
			result, readErr := openai.ReadPassthroughStreaming(ctx, resp, upstream.NewOutputContext(p.Sink()), responseOpts, startTime, reqModel, upstreamPassthroughModel)
			deliveryErr = readErr
			if result != nil {
				usage, usageState = result.Usage, result.UsageState
				responseID = strings.TrimSpace(result.ResponseID)
				imageCount, imageFrameCount, imageOutputSizes = result.ImageCount, result.ImageFrameCount, result.ImageOutputSizes
			}
		} else {
			responseOpts.NonStream.OnResponseID = observeResponseID(responseOpts.NonStream.OnResponseID, bindResponseOnce)
			responseOpts.NonStream.ClientStream = reqStream
			result, readErr := openai.ReadPassthroughNonStreaming(ctx, resp, p.Sink(), responseOpts, reqModel, upstreamPassthroughModel)
			deliveryErr = readErr
			if result != nil {
				usage, usageState = result.Usage, result.UsageState
				responseID = strings.TrimSpace(result.ResponseID)
				imageCount, imageFrameCount, imageOutputSizes = result.ImageCount, result.ImageFrameCount, result.ImageOutputSizes
			}
		}
		if deliveryErr == nil || errors.Is(deliveryErr, wire.ErrGIFResultInvalid) {
			bindResponseOnce(responseID)
			break
		}
		// An adopted Compact repair closes the rejected response through its
		// recovery callback. No other branch can outlive this exchange.
		if retryBody, fallbackModel, retry := p.CompactFromSignal(requestedModel, body, deliveryErr, compactModelFallbackRetried, resp); retry && upstream.TakeRepair(ctx, upstream.RepairCompact) {
			body = retryBody
			upstreamPassthroughModel = fallbackModel
			compactModelFallbackRetried = true
			continue
		}
		if failure, ok := compact.AsFailure(deliveryErr); ok {
			_ = resp.Body.Close()
			return nil, p.CompactFailure(ctx, resp, body, failure)
		}
		if streaming && responseOpts.ClientOutputStarted != nil && responseOpts.ClientOutputStarted(false) {
			bindResponseOnce(responseID)
		}
		_ = resp.Body.Close()
		return nil, deliveryErr
	}
	defer func() { _ = resp.Body.Close() }()
	serviceTier := requeststate.ExtractOpenAIServiceTierFromBody(body)
	p.UpdateCodexUsage(ctx, resp.Header)

	// Successful reading can leave token usage absent; return empty quantities
	// with response identity and timing so completion receives a consistent
	// observation shape.
	if usage == nil {
		usage = &wire.ForwardUsage{}
	}

	forwardResult := &gatewayexecution.Observation{
		RequestID:       resp.Header.Get("x-request-id"),
		UpstreamHeaders: resp.Header,
		ResponseID:      responseID,
		Usage:           *usage, UsageState: usageState,
		ModelIdentity:      gatewayexecution.ModelIdentity{Model: reqModel, UpstreamModel: upstreamPassthroughModel},
		ConversationResult: gatewayexecution.ConversationResult{UpstreamResponseServiceTier: p.ObservedServiceTier(), ServiceTier: p.ResolvedServiceTier(serviceTier), ReasoningEffort: reasoningEffort, OpenAIWSMode: false},
		Stream:             reqStream,
		Duration:           time.Since(startTime),
		Timings:            nil,
	}
	// Observed image output supplies the image billing identity and size evidence,
	// allowing completion to use media pricing for the returned generated-image
	// count.
	if imageCount > 0 {
		forwardResult.ImageReceipt = true
		forwardResult.ImageCount = imageCount
		forwardResult.ImageFrameCount = imageFrameCount
		forwardResult.ImageSize = imageSizeTier
		forwardResult.ImageInputSize = imageInputSize
		forwardResult.ImageOutputSizes = imageOutputSizes
		forwardResult.BillingModel = imageBillingModel
	}
	return forwardResult, deliveryErr
}

// observeResponseID preserves the reader's own observer before binding the
// accepted response to its provider.
func observeResponseID(prior, bind func(string)) func(string) {
	return func(id string) {
		if prior != nil {
			prior(id)
		}
		bind(id)
	}
}

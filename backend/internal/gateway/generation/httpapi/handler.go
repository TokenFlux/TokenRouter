package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaygrok "github.com/TokenFlux/TokenRouter/internal/gateway/provider/grok"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewayvideo "github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// handler.go coordinates image and video admission with one generation attempt owner.

// Handler owns the HTTP entry and its selected provider exchanges.
type Handler struct {
	Policy           gatewayhttp.ClientPolicy
	Diagnoser        routing.ModelAvailabilityDiagnoser
	ImageConversion  *gatewayexchange.ImageConversion
	BoundVideo       func(context.Context, *int64, int64) (*gatewayadapter.SelectionResult, error)
	UpdateCodexUsage func(context.Context, int64, http.Header)

	gatewayhttp.Operation
	CostGuard         *admission.APICostGuard
	Prices            *billing.PriceResolver
	VideoTasks        *gatewayvideo.VideoTasks
	ImageKeepalive    time.Duration
	Isolate           func(context.Context, *apikey.APIKey, int64, string, string) error
	AcquireImage      func(*gin.Context, bool) (func(), bool)
	EligibilityProber gatewaygrok.GrokMediaEligibilityProber
	SelectImages      func(context.Context, *int64, string, string, map[int64]struct{}) (*gatewayadapter.SelectionResult, scheduler.PlatformDecision, error)
	ForwardImages     func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, []byte, *upstream.ImageRequest, ...egress.TLSFingerprintRouterMatchResult) (*gatewayexecution.Observation, error)
	ForwardGrokMedia  func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, grok.GrokMediaEndpoint, string, *upstream.ImageRequest, []byte, string) (*gatewayexecution.Observation, error)
	VideoContent      func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, string, func(*gatewayexecution.Observation)) (*gatewayexecution.Observation, error)
}

// GrokMediaInput carries the parsed model, video label, and moderation content.
type GrokMediaInput struct {
	Image           pricing.ImageTokenEstimateInput // generation options from the existing parse
	VideoResolution string                          // normalized video billing label
	Model           string                          // parsed media request model
	ModerationBody  []byte                          // normalized moderation request bytes
}

// Images admits a parsed image request and delegates serial provider attempts
// to gatewaygeneration.Run. Authentication and required services precede body
// reading; group mapping determines selection capability before image
// permission and moderation. Entry registers image and user cleanup at request
// exit; shared user admission also releases its reservation on cancellation.
//
// Funding is checked after user admission, then a supplied explicit session
// is checked for ownership. Parsed input, original bytes, group mapping and
// the selection model remain separate in GenerationHTTPInput, allowing
// forwarding and completion to use their respective identities. ImageContext
// marks endpoint intent before the attempt adapter is constructed.
func (h *Handler) Images(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	streamStarted := false
	defer gatewayhttp.RecoverOutput(c, &streamStarted)
	started := time.Now()
	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 401, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 500, "api_error", "User context not found")
		return
	}
	log := gatewayhttp.RequestLogger(c, "handler.openai_gateway.images", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID))
	if !h.Dependencies.Ensure(c, log) {
		return
	}
	body, ok := gatewayhttp.ReadOperationBody(c, gatewayhttp.DefaultOpenAIErrorOutput().WriteError)
	if !ok {
		return
	}
	gatewayhttp.ObserveOperationRequest(c, "", false, false)
	parsed, err := upstream.ParseImageRequest(c.Request.URL.Path, c.GetHeader("Content-Type"), body)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, upstream.ErrImagePartTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, "invalid_request_error", err.Error())
		return
	}
	if parsed.Model == "" {
		parsed.Model = access.Group.EffectiveImageModel()
		result := access.LookupModelMapping(parsed.Model)
		if result.Conflict {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusBadRequest, "model_mapping_conflict", "ambiguous model mapping")
			return
		}
		parsed.Model = result.Target
		if parsed.Model == "" {
			parsed.Model = routing.DefaultImageModel
		}
	}
	requestModel := parsed.Model
	imageCtx := requeststate.WithClientProtocol(c.Request.Context(), parsed.Protocol())
	c.Request = c.Request.WithContext(requeststate.WithImageIntent(imageCtx, parsed.ImageIntent()))
	_, mapping := h.Plan(c, access, requestModel, true)
	routingModel := strings.TrimSpace(mapping.MappedModel)
	if routingModel == "" {
		routingModel = strings.TrimSpace(requestModel)
	}
	log = log.With(zap.String("model", requestModel), zap.Bool("stream", parsed.Stream), zap.Bool("multipart", parsed.Multipart), zap.String("img_quality", parsed.Image.Quality), zap.String("img_size", parsed.Image.Size))
	if !access.Group.AllowsImageGeneration() {
		gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 403, "permission_error", gatewayimage.ImageGenerationPermissionMessage)
		return
	}
	review := parsed.ModerationBody()
	if h.moderateImage(c, log, access, subject, requestModel, review) {
		return
	}
	gatewayhttp.SetOpenAICyberWarningRequestSnapshot(c, moderation.ContentModerationProtocolOpenAIImages, review)
	release, ok := h.AcquireImage(c, streamStarted)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	gatewayhttp.ObserveOperationRequest(c, requestModel, parsed.Stream, true)
	h.BindErrors(c)
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
	routingStarted := time.Now()
	userRelease, ok := h.AcquireUser(c, subject.UserID, subject.Concurrency, parsed.Stream, &streamStarted, log)
	if !ok {
		return
	}
	if userRelease != nil {
		defer userRelease()
	}
	if failure := h.FundingFailure(c, false); failure != nil {
		log.Info("openai.images.billing_eligibility_check_failed", zap.Error(failure.Err))
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, failure.Status, failure.Code, failure.Message, streamStarted)
		return
	}
	sessionHash := gatewayhttp.GenerateExplicitOpenAISessionHash(c, body)
	if sessionHash != "" && h.handleOpenAISessionIsolationError(c, h.Isolate(c.Request.Context(), access, subject.UserID, session.SessionIsolationSourceOpenAI, sessionHash), streamStarted) {
		return
	}
	ctx := requeststate.WithOpenAIImagesEndpoint(requeststate.WithOpenAIImageGenerationIntent(c.Request.Context()))
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	attempt := &generationRequestAdapter{h: h, c: c, apiKey: access, subject: subject, subscription: subscription, reqLog: log, streamStarted: &streamStarted, parsed: parsed, body: body, requestModel: requestModel, routingModel: routingModel, sessionHash: sessionHash, groupMapping: mapping, contentType: c.GetHeader("Content-Type")}
	plan := capability.PlanExecution(parsed.Protocol(), parsed.Protocol(), parsed.ImageIntent())
	gatewaygeneration.Run(ctx, gatewaygeneration.GenerationRequest{Operation: plan.Operation, Body: body, Stream: parsed.Stream, MaxSwitches: h.MaxSwitches, RoutingStarted: routingStarted}, attempt)
}

// GrokVideoGeneration dispatches the request to Grok video creation
// admission.
func (h *Handler) GrokVideoGeneration(c *gin.Context) { h.GrokMedia(c, "videos_generations", "") }

// GrokVideoEdit dispatches the request to Grok video editing admission.
func (h *Handler) GrokVideoEdit(c *gin.Context) { h.GrokMedia(c, "videos_edits", "") }

// GrokVideoExtension dispatches the request to Grok video extension
// admission.
func (h *Handler) GrokVideoExtension(c *gin.Context) { h.GrokMedia(c, "videos_extensions", "") }

// GrokVideoStatus looks up the video task identified by the route request_id.
func (h *Handler) GrokVideoStatus(c *gin.Context) {
	h.GrokMedia(c, "video_status", c.Param("request_id"))
}

// GrokVideoContent retrieves content for the video task identified by route
// request_id.
func (h *Handler) GrokVideoContent(c *gin.Context) {
	h.GrokMedia(c, "video_content", c.Param("request_id"))
}

// GrokMedia admits generation or saved-video lookup before delegating
// provider attempts. Lookup reads no body and requires a task ID; generation
// requires a parsed model and applies image permission, moderation and local
// image admission. Both paths reserve user capacity for the HTTP request.
//
// An unresolved composite lookup restores the saved group and provider before
// execution, and that case skips the subsequent funding check. Other requests
// check funding after user admission. Lookup bypasses scheduling after resolving the task owner. Group mapping rewrites forwarding bytes while original input
// stays retained, and one video creation timestamp is carried through the
// attempt adapter. New video requests also validate the resolution before
// admission so their eventual usage label fits persistent storage.
func (h *Handler) GrokMedia(c *gin.Context, endpoint, requestID string) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	streamStarted := false
	defer gatewayhttp.RecoverOutput(c, &streamStarted)
	started := time.Now()
	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 401, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 500, "api_error", "User context not found")
		return
	}
	log := gatewayhttp.RequestLogger(c, "handler.openai_gateway.grok_media", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID), zap.String("endpoint", endpoint))
	if !h.Dependencies.Ensure(c, log) {
		return
	}
	operation := gatewaygrok.GrokMediaPlan(grok.GrokMediaEndpoint(endpoint)).Operation
	lookup := operation.Lifecycle() == capability.ResourceLifecycle
	generation := operation.Lifecycle() == capability.JobLifecycle || operation.IsImage()
	var body []byte
	contentType := c.GetHeader("Content-Type")
	if !lookup {
		body, ok = gatewayhttp.ReadOperationBody(c, gatewayhttp.DefaultOpenAIErrorOutput().WriteError)
		if !ok {
			return
		}
		if err := grok.ValidateGrokMediaRequest(contentType, body); err != nil {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
			return
		}
	}
	parsed := parseGrok(contentType, body)
	if operation.Lifecycle() == capability.JobLifecycle {
		if err := pricing.ValidateVideoBillingResolution(parsed.VideoResolution); err != nil {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", err.Error())
			return
		}
	}
	requestModel := parsed.Model
	routingModel := strings.TrimSpace(requestModel)
	if generation && strings.TrimSpace(requestModel) == "" {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", "model is required")
		return
	}
	if lookup && strings.TrimSpace(requestID) == "" {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", "request_id is required")
		return
	}
	log = log.With(zap.String("model", requestModel))
	gatewayhttp.ObserveOperationRequest(c, requestModel, false, true)
	bound := int64(0)
	compositeLookup := lookup && access.IsComposite && access.GroupID == nil
	// A model-free composite lookup restores the original video owner
	// before current request routing, so later selection remains tied to
	// that saved provider.
	if compositeLookup {
		var err error
		access, bound, err = h.resolveVideoOwner(c, access, requestID, subject.UserID)
		if err != nil || access == nil || bound <= 0 {
			log.Info("grok_media.video_lookup_owner_binding_missing", zap.Error(err))
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 404, "not_found_error", "Video request not found")
			return
		}
		log = log.With(zap.Any("resolved_group_id", access.GroupID))
	}
	if generation {
		if !access.Group.AllowsImageGeneration() {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 403, "permission_error", gatewayimage.ImageGenerationPermissionMessage)
			return
		}
		if len(parsed.ModerationBody) > 0 && h.moderateImage(c, log, access, subject, requestModel, parsed.ModerationBody) {
			return
		}
		release, acquired := h.AcquireImage(c, streamStarted)
		if !acquired {
			return
		}
		if release != nil {
			defer release()
		}
	}
	h.BindErrors(c)
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
	release, ok := h.AcquireUser(c, subject.UserID, subject.Concurrency, false, &streamStarted, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	// Saved composite task lookup retains its restored ownership and skips
	// this funding check; generation and ordinary lookup still check after
	// user admission.
	if !compositeLookup {
		if failure := h.FundingFailure(c, false); failure != nil {
			log.Info("grok_media.billing_eligibility_check_failed", zap.Error(failure.Err))
			if failure.RetryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
			}
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, failure.Status, failure.Code, failure.Message)
			return
		}
	}
	if lookup {
		if bound <= 0 {
			var err error
			bound, err = h.VideoTasks.ResolveGrokMediaVideoRequestProvider(c.Request.Context(), access.GroupID, requestID, subject.UserID, access.ID)
			if err != nil || bound <= 0 {
				log.Info("grok_media.video_lookup_owner_binding_missing", zap.Error(err))
				gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 404, "not_found_error", "Video request not found")
				return
			}
		}
		h.AccessVideo(c, grok.GrokMediaEndpoint(endpoint), strings.TrimSpace(requestID), bound, log, &streamStarted)
		return
	}
	sessionHash := gatewayhttp.GenerateExplicitOpenAISessionHash(c, body)
	ctx, mapping := h.Plan(c, access, routingModel, false)
	forwardBody, forwardType, err := gatewaygeneration.RewriteMappedMediaBody(body, contentType, mapping.Mapped, mapping.MappedModel)
	if err != nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", "Failed to rewrite request model")
		return
	}
	created := ""
	if operation.Lifecycle() == capability.JobLifecycle {
		created = gatewayvideo.GrokVideoPendingCreatedAtNow()
	}
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	attempt := &generationRequestAdapter{h: h, c: c, apiKey: access, subject: subject, subscription: subscription, reqLog: log, streamStarted: &streamStarted, grok: true, grokImage: parsed.Image, body: body, requestModel: requestModel, routingModel: routingModel, sessionHash: sessionHash, groupMapping: mapping, endpoint: grok.GrokMediaEndpoint(endpoint), requestID: requestID, contentType: forwardType, videoCreated: created}
	gatewaygeneration.Run(ctx, gatewaygeneration.GenerationRequest{Body: forwardBody, MaxSwitches: h.MaxSwitches, RoutingStarted: time.Now(), Operation: operation}, attempt)
}

func parseGrok(contentType string, body []byte) GrokMediaInput {
	value := gatewaygrok.GrokMediaCodec().ParseGrokMediaRequest(contentType, body)
	size := value.ImageResolution
	if size == "" {
		size = value.Size
	}
	options := pricing.ImageTokenEstimateInput{Prompt: value.Prompt, Quality: value.Quality, ImageSize: size, OutputCount: value.N, SourceCount: len(value.Uploads) + len(value.InputImageURLs)}
	return GrokMediaInput{Image: options, Model: value.Model, VideoResolution: value.Resolution, ModerationBody: value.ModerationBody()}
}

func (h *Handler) resolveVideoOwner(c *gin.Context, key *apikey.APIKey, requestID string, userID int64) (*apikey.APIKey, int64, error) {
	key, provider, err := h.resolveCompositeGrokVideoAPIKey(c.Request.Context(), key, requestID, userID)
	if err != nil || key == nil || provider <= 0 {
		return key, provider, err
	}
	// Publish all request views after ownership resolution succeeds, so routing
	// and failure diagnostics observe the same saved group and authenticated Key.
	c.Set(string(keyhttp.ContextKeyAPIKey), key)
	keyhttp.SetOpsFallbackAPIKey(c, key)
	c.Request = c.Request.WithContext(requeststate.WithGroup(c.Request.Context(), key.Group))
	return key, provider, nil
}

func (h *Handler) moderateImage(c *gin.Context, log *zap.Logger, key *apikey.APIKey, subject authctx.AuthSubject, model string, body []byte) bool {
	decision := h.Moderate(c, log, key, subject, moderation.ContentModerationProtocolOpenAIImages, model, body)
	if decision == nil || !decision.Blocked {
		return false
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, gatewayhttp.ContentModerationStatus(decision), gatewayhttp.ContentModerationErrorCode(decision), decision.Message)
	return true
}

func (h *Handler) handleOpenAISessionIsolationError(c *gin.Context, err error, started bool) bool {
	if err == nil {
		return false
	}
	// Ownership conflicts have a permission response; unavailable isolation
	// checks use a temporary-service response so explicit sessions do not
	// proceed unchecked.
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, http.StatusForbidden, "permission_error", session.SessionIsolationConflictMessage, started)
		return true
	}
	gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable", started)
	return true
}

func (h *Handler) ensureGrokMediaProviderEligibility(ctx context.Context, value *gatewayadapter.ExecutionProvider) (bool, string, error) {
	var probe gatewaygrok.GrokMediaEligibilityProber
	if h != nil {
		probe = h.EligibilityProber
	}
	return gatewaygrok.CheckGrokMediaEligibility(ctx, value, probe)
}

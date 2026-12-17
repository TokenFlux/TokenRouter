package textattempt

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// group_fallback.go switches eligible failed attempts to an admitted fallback
// group.
// A prompt-too-long attempt can move to the configured invalid-request fallback
// group once before output or cancellation ends recovery. The destination is
// resolved against the effective key and client protocol, then checked for
// active group identity and permission before any request state is replaced.
//
// Changing groups replaces the effective key, subscription, route, and mapped
// body together for the next attempt. Sticky prefetch from the old group is
// cleared before looking up the destination binding, while the surrounding
// request context keeps any forced-platform restriction. Existing session
// attempts are reset only after the new state is bound.

// GroupFallbackPorts authorizes a fallback group and plans its effective
// request route.
type GroupFallbackPorts struct {
	// Resolve reauthorizes the effective key for the target group and
	// protocol, returning that group's key snapshot and subscription before
	// request state changes.
	Resolve func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error)
	// Plan supplies the target key's route for the original requested
	// model. The switch binds that plan before rebuilding the next
	// attempt's model and body.
	Plan func(context.Context, *apikey.APIKey, string) routing.RoutePlan
}

// TryGroupFallback handles one configured group switch after a prompt-too-long
// failure. It requires an active request with unwritten output, a key group,
// valid target, and callable Resolve and Plan operations. Unsupported causes
// and exhausted guards return unhandled; authorization or destination
// validation failures write terminal output.
//
// The one-switch flag is set before authorization, so a failed destination
// consumes this opportunity. A successful switch clears old sticky prefetch,
// binds the new key and subscription with the new route, rebuilds the body from
// canonical input, and resets session attempts before requesting another
// provider attempt.
func (b *textSession) TryGroupFallback(cause error) (handled, retry bool) {
	var tooLong *antigravity.PromptTooLongError
	if !errors.As(cause, &tooLong) || b.groupFallbackUsed || b.apiKey == nil || b.apiKey.Group == nil || b.previousResponseID != "" {
		return false, false
	}
	if !b.CanAttempt() || gatewayhttp.IsResponseCommitted(b.c) || gatewayhttp.TerminalSSEDelivered(b.c) || b.c.Writer.Written() || (b.streamStarted != nil && *b.streamStarted) {
		return false, false
	}
	target := b.apiKey.Group.FallbackGroupIDOnInvalidRequest
	ports := b.bindings.Fallback
	if target == nil || *target <= 0 || *target == b.apiKey.Group.ID || ports.Resolve == nil || ports.Plan == nil {
		if source, _ := requeststate.ClientProtocolFromContext(b.Context()); source == protocol.ProtocolAnthropicMessages && b.bindings.Forward.WriteMappedClaudeError != nil && b.provider != nil {
			_ = b.bindings.Forward.WriteMappedClaudeError(b.c, b.provider, tooLong.StatusCode, tooLong.RequestID, tooLong.Body)
			return true, false
		}
		return false, false
	}
	// Consume the single destination attempt before authorization,
	// preventing repeated resolution of a failed or invalid fallback within
	// this same request.
	b.groupFallbackUsed = true
	source, _ := requeststate.ClientProtocolFromContext(b.Context())
	key, subscription, err := ports.Resolve(b.Context(), b.apiKey, *target, source)
	if err != nil {
		status, kind, message, retryAfter := gatewayhttp.BillingErrorDetails(err)
		if retryAfter > 0 {
			b.c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		b.writeError(status, kind, "", message)
		return true, false
	}
	if key == nil || key.ID != b.apiKey.ID || key.Group == nil || key.GroupID == nil || *key.GroupID != *target || key.Group.ID != *target || !key.Group.IsActive() || !key.Group.AllowsClientProtocol(source) {
		b.writeError(http.StatusForbidden, "permission_error", "", "fallback group does not allow this protocol")
		return true, false
	}
	// The destination may deny a mode the original group allowed. Reject
	// before binding new funding or allowing the next provider to see the body.
	if requeststate.ResponsesFeatures(b.Context()).Persistent && !key.Group.AllowsOpenAIPersistent() {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		gatewayhttp.DefaultOpenAIErrorOutput().StreamError(b.c, http.StatusForbidden, "permission_error", "Persistent reasoning is disabled for this group", false)
		return true, false
	}
	ctx := requeststate.WithGroup(b.Context(), key.Group)
	if single := b.bindings.Selection.SingleProviderGroup; single != nil {
		ctx = requeststate.WithSingleProviderRetry(ctx, single(ctx, key.GroupID))
	}
	ctx = apikey.WithRuntimeAPIKey(ctx, key)
	// Clear old-group sticky prefetch before consulting the destination,
	// keeping the previous group's provider affinity from being reused by
	// the next selection.
	ctx = requeststate.WithPrefetchedStickySession(ctx, 0, 0)
	if b.bindings.Sessions.StickyProviderID != nil {
		id := b.bindings.Sessions.StickyProviderID(ctx, key.GroupID, b.sessionHash)
		ctx = requeststate.WithPrefetchedStickySession(ctx, id, key.Group.ID)
	}
	// Publish destination key, subscription, context and route as the next
	// attempt state, then rebuild canonical input so model selection and
	// body stay aligned.
	plan := ports.Plan(ctx, key, b.reqModel)
	ctx, plan, admitted, err := gatewayhttp.PrepareTextRoute(ctx, key.Group, plan, source, b.body)
	if err != nil {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		b.writeError(http.StatusForbidden, "permission_error", "", err.Error())
		return true, false
	}
	selectionCtx := ctx
	if source == protocol.ProtocolOpenAIResponses {
		// The destination can remap a text model to an image model. Recheck
		// permission and try the image slot without queuing behind a held user slot.
		mapped, model, image := gatewayhttp.GroupMappedImageIntent(media.OpenAIResponsesEndpoint, b.reqModel, admitted, plan.Mapping(), b.requestPlatform, b.bindings.Forward.ReplaceModelInBody)
		explicit := gatewaycapture.ImageIntent().IsExplicitImageGenerationIntent(media.OpenAIResponsesEndpoint, model, mapped)
		if explicit && !routing.GroupAllowsResponsesImages(key.Group) {
			gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
			b.writeError(http.StatusForbidden, "permission_error", "", media.ImageGenerationPermissionMessage)
			return true, false
		}
		selectionCtx = media.WithResponsesImageSelection(ctx, mapped, media.ResponsesImageSelectionFromContext(b.selectionCtx).Codex)
		if explicit {
			if b.acquireImage != nil && !b.acquireImage() {
				return true, false
			}
			selectionCtx = requeststate.WithOpenAIImageGenerationIntent(selectionCtx)
		}
		b.requiredCapability = textflow.RequiredResponsesCapability(explicit, b.nativeCompactionV2, b.legacyCompact, b.requestPlatform)
		gatewayhttp.SetOpenAIImageIntentHint(b.c, image)
		admitted = mapped
	}
	b.c.Request = b.c.Request.WithContext(ctx)
	gatewayhttp.PublishTextFunding(b.c, key, subscription)
	b.apiKey, b.subscription, b.selectionCtx = key, subscription, selectionCtx
	b.groupMapping = plan.Mapping()
	b.forwardModel = b.groupMapping.MappedModel
	if b.forwardModel == "" {
		b.forwardModel = b.reqModel
	}
	if source == protocol.ProtocolOpenAIResponses {
		b.forwardBody = admitted
	} else {
		b.prepareForwardBody(admitted)
	}
	if b.source == protocol.ProtocolGeminiGenerateContent {
		b.signatureState = requeststate.GeminiSignatureState{BoundProviderID: requeststate.ExecutionHintsFromContext(ctx).PrefetchedStickyProviderID.Value}
		b.useDigestFallback = false
		b.cleanNativeSignatures = true
	}
	// Retire old-group session registrations after the new request state is
	// installed; Reset allows subsequent acquisitions to register
	// destination-group attempts independently.
	if b.sessionAttempts != nil {
		b.sessionAttempts.Reset()
	}
	return true, true
}

func (b *textSession) prepareForwardBody(admitted []byte) {
	b.forwardBody = admitted
	if b.source != protocol.ProtocolGeminiGenerateContent && b.groupMapping.Mapped && b.bindings.Forward.ReplaceModelInBody != nil {
		b.forwardBody = b.bindings.Forward.ReplaceModelInBody(admitted, b.groupMapping.MappedModel)
	}
}

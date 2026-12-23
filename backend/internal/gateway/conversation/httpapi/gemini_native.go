package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tokenestimate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// gemini_native.go prepares native Gemini model actions, resolves session
// affinity, and invokes selected text execution.
// Native Gemini requests carry their model in the URL while conversation
// identity comes from request content and client metadata. Prompt replacement
// precedes moderation, session hashing and forwarding so those consumers
// examine the same body. Group mapping resolves the execution model, and the
// original URL model remains available for response and billing state.
//
// An explicit CLI directory digest is checked for session ownership before
// scheduling. A cached binding establishes the signature owner. User concurrency is acquired before the final funding
// check, and native requests disable Messages heartbeat output so waiting does
// not inject another protocol's frames.

// GeminiCLITmpDirRegex extracts the first sixty-four hexadecimal characters
// after a Gemini CLI temporary-directory prefix for request session identity.
var GeminiCLITmpDirRegex = regexp.MustCompile(`/\.gemini/tmp/([A-Fa-f0-9]{64})`)

// GeminiServices supplies model-action validation, signature affinity and
// the shared concurrency resources for Gemini requests.
type GeminiServices struct {
	Images        *gatewayhttp.OpenAIHTTPResources
	Concurrency   *gatewayhttp.ConcurrencyHelper
	ValidateModel func(string) bool
	Lookup        func(context.Context, *int64, string) (int64, error)
}

// geminiNativeIsolationError reports whether an isolation error was presented
// to the client. Nil returns false; a session conflict writes 403 and other
// errors write 503 using the native Google envelope.
func geminiNativeIsolationError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		gatewayhttp.WriteGoogleError(c, 403, session.SessionIsolationConflictMessage)
	} else {
		gatewayhttp.WriteGoogleError(c, 503, "Service temporarily unavailable")
	}
	return true
}

// GeminiV1BetaModels prepares the URL model action and invokes native Gemini
// execution after authentication, group permission, prompt replacement and
// moderation. Callers supply authenticated key and subject state through
// middleware. The user slot is released on completion or client cancellation,
// and funding is checked again after waiting.
//
// CLI identity is checked for ownership before provider execution. A cached
// association supplies the provider hint. The execution request keeps
// the original model beside its group-mapped Gemini model and signature state
// so forwarding and completion can interpret each identity at its owning
// layer.
// @project-doc docs/interfaces/gemini_upstream.md#gemini_protocol_dispatch
func (h *TextHandler) GeminiV1BetaModels(c *gin.Context) {
	h.serveText(c, protocol.ProtocolGeminiGenerateContent)
}

// prepareGemini resolves URL actions and recovers sticky signature state.
func (h *TextHandler) prepareGemini(c *gin.Context, in *textIngress) {
	apiKey, authSubject, reqLog, body := in.key, in.subject, in.log, in.body
	modelName, action := in.model, in.action
	stream := action == "streamGenerateContent"
	reqLog = reqLog.With(zap.String("model", modelName), zap.String("action", action), zap.Bool("stream", stream))
	var err error
	apiKey, err = gatewayhttp.ResolveClientGroupForRequest(c, h.bindings.ClientGroupFallback, apiKey, protocol.ProtocolGeminiGenerateContent)
	if err != nil {
		gatewayhttp.WriteClientGroupFallbackError(c, err, func(c *gin.Context, status int, _, message string) { gatewayhttp.WriteGoogleError(c, status, message) })
		return
	}
	gatewayhttp.SetOpsRequestContext(c, modelName, stream)
	gatewayhttp.SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(stream, false)))
	// Reject syntactically valid JSON bodies that contain duplicate keys or
	// non-canonical protocol field casing before prompt replacement or moderation;
	// non-JSON bytes still pass through moderation first and are rejected below.
	if len(body) > 0 && gjson.ValidBytes(body) {
		if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
			gatewayhttp.LogRequestBodyParseFailure(reqLog, body, err)
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, gatewayhttp.RequestBodyParseErrorMessage(err))
			return
		}
	}
	// Apply prompt replacement before moderation, session hashing, and forwarding so they use the same body.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "gemini")

	if !h.moderateText(c, in, apiKey, reqLog, modelName, stream, body) {
		return
	}
	if len(body) > 0 {
		if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
			gatewayhttp.LogRequestBodyParseFailure(reqLog, body, err)
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, gatewayhttp.RequestBodyParseErrorMessage(err))
			return
		}
	}

	// Unwrap optional generateContentRequest countTokens wrappers on a read-only
	// inspection slice so affinity inspects inner fields
	// while forwarding preserves the client's original request envelope.
	inspectionBody := body
	if action == "countTokens" {
		if unwrapped, uErr := tokenestimate.UnwrapGeminiCountTokensBody(body); uErr == nil && len(unwrapped) > 0 {
			inspectionBody = unwrapped
		}
	}

	var imageIntent protocol.ImageIntent
	if action == "generateContent" || action == "streamGenerateContent" {
		imageIntent, err = generatecontent.InspectImageIntent(body)
		if err != nil {
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Invalid generation or image configuration")
			return
		}
		c.Request = c.Request.WithContext(requeststate.WithImageIntent(c.Request.Context(), imageIntent))
	}
	// Keep one image slot across all attempts. Explicit requests may queue
	// before user admission. Inferred ones are only known after selection.
	var releaseImage func()
	acquireImage := func() bool {
		if releaseImage != nil {
			return true
		}
		var ok bool
		releaseImage, ok = h.Gemini.Images.AcquireImageSlot(c.Request.Context(), imageIntent.Explicit)
		if !ok {
			gatewayhttp.WriteGoogleError(c, http.StatusTooManyRequests, gatewayhttp.ImageConcurrencyLimitMessage)
		}
		return ok
	}
	if imageIntent.Explicit && !acquireImage() {
		return
	}
	defer func() {
		if releaseImage != nil {
			releaseImage()
		}
	}()
	original := body
	groupMappingRoutePlan, body, err := gatewayhttp.BindTextRoute(c, apiKey.Group, h.Plan(c.Request.Context(), apiKey, modelName), protocol.ProtocolGeminiGenerateContent, body)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusForbidden, err.Error())
		return
	}
	groupMapping := groupMappingRoutePlan.Mapping()
	reqModel := modelName // Client model before group mapping.
	if groupMapping.Mapped {
		modelName = groupMapping.MappedModel
	}

	// Native Google SDKs reject comment lines as JSON. Empty SSE events keep
	// admission waits active without inventing model output or closing retry
	// eligibility, while preserving the injected helper's ping interval.
	geminiConcurrency := h.Gemini.Concurrency.WithPingFormat(gatewayhttp.SSEPingFormatGemini)
	if action == "countTokens" {
		// Counting is a slot-free preflight entry: keep error-rule binding and
		// funding eligibility checks, skip user concurrency slots, and mark
		// selection as select-only so provider slots and sessions are skipped.
		gatewayhttp.BindErrorPassthroughService(c, h.bindings.Errors)
		if !h.checkUserEligibility(c, in, apiKey, reqLog) {
			return
		}
		c.Request = c.Request.WithContext(scheduler.WithSelectOnly(c.Request.Context()))
	} else {
		release, ok := h.admitUser(c, in, apiKey, stream, reqLog, geminiConcurrency)
		if release != nil {
			defer release()
		}
		if !ok {
			return
		}
	}

	sessionHash := ExtractGeminiCLISessionHash(c, body)
	explicitGeminiCLISession := sessionHash != ""
	if sessionHash == "" {
		// Without a CLI directory identity, shared detection uses parsed content and
		// caller metadata so ordinary native clients can still obtain sticky routing.
		// Session parsing is advisory: invalid input can leave no content seed while
		// execution still receives the request body for its selected native action.
		parsedReq, _ := requeststate.ParseGatewayRequest(requeststate.NewRequestBodyRefWithContext(c.Request.Context(), inspectionBody), capability.PlatformGemini)
		if parsedReq != nil {
			parsedReq.SessionContext = &requeststate.SessionContext{
				ClientIP:  clientip.GetClientIP(c),
				UserAgent: c.GetHeader("User-Agent"),
				APIKeyID:  apiKey.ID,
			}
		}
		sessionHash = session.GenerateSessionHash(parsedReq, slog.Info)
	}
	// Release cached validation entries after session parsing finishes so ordinary
	// SDK requests reuse ingress validation once and streaming retains no memo state.
	requeststate.ClearBodyValidationMemo(c.Request.Context())
	sessionKey := scheduler.GeminiSessionKey(sessionHash)
	if explicitGeminiCLISession {
		if err := h.Isolate(c.Request.Context(), apiKey, authSubject.UserID, session.SessionIsolationSourceGemini, sessionKey); geminiNativeIsolationError(c, err) {
			return
		}
	}

	// A sticky lookup is advisory: its error is discarded and missing affinity triggers signature cleanup.
	var sessionBoundProviderID int64
	if sessionKey != "" {
		sessionBoundProviderID, _ = h.Gemini.Lookup(c.Request.Context(), apiKey.GroupID, sessionKey)
		if sessionBoundProviderID > 0 {
			prefetchedGroupID := int64(0)
			if apiKey.GroupID != nil {
				prefetchedGroupID = *apiKey.GroupID
			}
			c.Request = c.Request.WithContext(requeststate.WithPrefetchedStickySession(c.Request.Context(), sessionBoundProviderID, prefetchedGroupID))
		}
	}

	request := &textSession{
		groupMapping: groupMappingRoutePlan.Mapping(), body: original, forwardBody: body, reqModel: reqModel,
		reqStream: stream, sessionHash: sessionKey,
		forwardModel:      modelName,
		action:            action,
		signatureState:    requeststate.GeminiSignatureState{BoundProviderID: sessionBoundProviderID},
		geminiConcurrency: geminiConcurrency,
	}
	if imageIntent.Infer && h.Gemini.Images != nil && h.Gemini.Images.ImageOptions != nil && h.Gemini.Images.ImageOptions.Enabled {
		in.acquireImage = acquireImage
	}
	h.executeText(c, in, apiKey, reqLog, request)
}

// ExtractGeminiCLISessionHash extracts a session seed from the first Gemini
// CLI temporary-directory pattern in the raw body. No match returns an empty
// string so admission can use shared content identity. A matched body requires
// a usable Gin context for the privileged-user header.
//
// When that trimmed header is present, SHA-256 combines it with the directory
// digest and returns hexadecimal text. Without it, the directory digest itself
// is returned. This distinguishes the same directory signal used by different
// privileged users while keeping clients that supply no such header eligible
// for native session detection.
func ExtractGeminiCLISessionHash(c *gin.Context, body []byte) string {
	match := GeminiCLITmpDirRegex.FindSubmatch(body)
	if len(match) < 2 {
		return "" // No CLI-specific session identity; the caller can use shared session detection.
	}
	tmpDirHash := string(match[1])

	privilegedUserID := strings.TrimSpace(c.GetHeader("x-gemini-api-privileged-user-id"))

	if privilegedUserID != "" {
		// Separate the user identity from the directory digest before hashing, so
		// another privileged user presenting that directory signal gets a different key.
		combined := privilegedUserID + ":" + tmpDirHash
		hash := sha256.Sum256([]byte(combined))
		return hex.EncodeToString(hash[:])
	}

	// Directory-only clients retain their existing seed; admission adds the
	// Gemini namespace and performs ownership isolation when that seed is explicit.
	return tmpDirHash
}

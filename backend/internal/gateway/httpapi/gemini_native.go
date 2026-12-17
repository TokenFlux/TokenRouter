package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tokenestimate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// gemini_native.go prepares native Gemini model actions, resolves session
// affinity, and invokes selected text execution.
// Native Gemini requests carry their model in the URL while conversation
// identity comes from request content and client metadata. Prompt replacement
// precedes moderation, digest matching and forwarding so those consumers
// examine the same body. Group mapping resolves the execution model, and the
// original URL model remains available for response and billing state.
//
// An explicit CLI directory digest is checked for session ownership before
// scheduling. A cached provider association bypasses conversation-chain
// matching; otherwise a matching digest chain can recover a prior session and
// seed sticky selection. User concurrency is acquired before the final funding
// check, and native requests disable Messages heartbeat output so waiting does
// not inject another protocol's frames.

// GeminiCLITmpDirRegex extracts the first sixty-four hexadecimal characters
// after a Gemini CLI temporary-directory prefix for request session identity.
var GeminiCLITmpDirRegex = regexp.MustCompile(`/\.gemini/tmp/([A-Fa-f0-9]{64})`)

// GeminiPathParseError carries the client-visible native model-action path
// failure.
type GeminiPathParseError struct {
	message string // client path error
}

// WriteGoogleError writes a Google JSON error with the selected HTTP status.
// Model-attribute failure state can replace status and message before the
// shared HTTP-to-Google status mapping chooses the error name.
func WriteGoogleError(c *gin.Context, status int, message string) {
	status, message = modelAttributeError(c, status, message)
	body, _ := json.Marshal(gin.H{"error": gin.H{"code": status, "message": message, "status": HTTPStatusToGoogleStatus(status)}})
	writeGoogleErrorBody(c, status, body)
}

// geminiNativeIsolationError reports whether an isolation error was presented
// to the client. Nil returns false; a session conflict writes 403 and other
// errors write 503 using the native Google envelope.
func geminiNativeIsolationError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		WriteGoogleError(c, 403, session.SessionIsolationConflictMessage)
	} else {
		WriteGoogleError(c, 503, "Service temporarily unavailable")
	}
	return true
}

// Error returns the client-facing message stored in this path parse error.
func (e *GeminiPathParseError) Error() string { return e.message }

// GeminiV1BetaModels prepares the URL model action and invokes native Gemini
// execution after authentication, group permission, prompt replacement and
// moderation. Callers supply authenticated key and subject state through
// middleware. The user slot is released on completion or client cancellation,
// and funding is checked again after waiting.
//
// CLI identity is checked for ownership before provider execution. A cached
// association supplies the provider hint; when absent, digest matching can
// recover a conversation and bind its provider. The execution request keeps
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
	apiKey, err = resolveClientGroupForRequest(c, h.backend, apiKey, protocol.ProtocolGeminiGenerateContent)
	if err != nil {
		writeClientGroupFallbackError(c, err, func(c *gin.Context, status int, _, message string) { WriteGoogleError(c, status, message) })
		return
	}
	h.backend.ObserveRequest(c, modelName, stream)
	h.backend.ObserveEndpoint(c, stream)
	// Reject syntactically valid JSON bodies that contain duplicate keys or
	// non-canonical protocol field casing before prompt replacement or moderation;
	// non-JSON bytes still pass through moderation first and are rejected below.
	if len(body) > 0 && gjson.ValidBytes(body) {
		if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
			LogRequestBodyParseFailure(reqLog, body, err)
			WriteGoogleError(c, http.StatusBadRequest, RequestBodyParseErrorMessage(err))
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
			LogRequestBodyParseFailure(reqLog, body, err)
			WriteGoogleError(c, http.StatusBadRequest, RequestBodyParseErrorMessage(err))
			return
		}
	}

	// Unwrap optional generateContentRequest countTokens wrappers on a read-only
	// inspection slice so digest affinity inspects inner fields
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
			WriteGoogleError(c, http.StatusBadRequest, "Invalid generation or image configuration")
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
		releaseImage, ok = h.Gemini.Images.acquireImageSlot(c.Request.Context(), imageIntent.Explicit)
		if !ok {
			WriteGoogleError(c, http.StatusTooManyRequests, imageConcurrencyLimitMessage)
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
	groupMappingRoutePlan, body, err := bindTextRoute(c, apiKey.Group, h.backend.Plan(c.Request.Context(), apiKey, modelName), protocol.ProtocolGeminiGenerateContent, body)
	if err != nil {
		WriteGoogleError(c, http.StatusForbidden, err.Error())
		return
	}
	groupMapping := groupMappingRoutePlan.Mapping()
	reqModel := modelName // Client model before group mapping.
	if groupMapping.Mapped {
		modelName = groupMapping.MappedModel
	}

	subscription, _ := SubscriptionFromContext(c)

	// Native Google SDKs reject comment lines as JSON. Empty SSE events keep
	// admission waits active without inventing model output or closing retry eligibility.
	geminiConcurrency := NewConcurrencyHelper(h.Gemini.Concurrency.Service(), SSEPingFormatGemini, 0)
	release, ok := h.admitUser(c, in, apiKey, stream, reqLog, geminiConcurrency)
	if release != nil {
		defer release()
	}
	if !ok {
		return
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
	sessionKey := sessionHash
	if sessionHash != "" {
		sessionKey = "gemini:" + sessionHash
	}
	if explicitGeminiCLISession {
		if err := h.backend.Isolate(c.Request.Context(), apiKey, authSubject.UserID, session.SessionIsolationSourceGemini, sessionKey); geminiNativeIsolationError(c, err) {
			return
		}
	}

	// A sticky lookup is advisory: its error is discarded and the returned identity
	// controls whether the following digest path searches for a conversation association.
	var sessionBoundProviderID int64
	if sessionKey != "" {
		sessionBoundProviderID, _ = h.Gemini.Sessions.CachedSession(c.Request.Context(), apiKey.GroupID, sessionKey)
		if sessionBoundProviderID > 0 {
			prefetchedGroupID := int64(0)
			if apiKey.GroupID != nil {
				prefetchedGroupID = *apiKey.GroupID
			}
			h.Gemini.Sessions.Prefetch(c, sessionBoundProviderID, prefetchedGroupID)
		}
	}

	// Digest recovery runs only after the sticky lookup found no provider. It
	// compares the mapped model and content chain within this caller's prefix.
	var geminiDigestChain string
	var geminiPrefixHash string
	var geminiSessionUUID string
	var matchedDigestChain string
	useDigestFallback := sessionBoundProviderID == 0

	if useDigestFallback {
		// Malformed JSON or an empty conversation skips digest recovery; forwarding
		// still uses the supplied body, so identity discovery does not replace payload validation.
		var geminiReq protocolgemini.GeminiRequest
		if err := json.Unmarshal(inspectionBody, &geminiReq); err == nil && len(geminiReq.Contents) > 0 {
			geminiDigestChain = h.Gemini.Sessions.DigestChain(&geminiReq)
			if geminiDigestChain != "" {
				userAgent := c.GetHeader("User-Agent")
				clientIP := clientip.GetClientIP(c)
				geminiPrefixHash = h.Gemini.Sessions.PrefixHash(
					authSubject.UserID,
					apiKey.ID,
					clientIP,
					userAgent,
					"",
					modelName,
				)

				foundUUID, foundProviderID, foundMatchedChain, found := h.Gemini.Sessions.FindSession(
					c.Request.Context(),
					geminiGroupID(apiKey.GroupID),
					geminiPrefixHash,
					geminiDigestChain,
				)
				if found {
					matchedDigestChain = foundMatchedChain
					sessionBoundProviderID = foundProviderID
					geminiSessionUUID = foundUUID
					reqLog.Info("gemini.digest_fallback_matched",
						zap.String("session_uuid_prefix", GeminiShortPrefix(foundUUID, 8)),
						zap.Int64("provider_id", foundProviderID),
						zap.String("digest_chain", TruncateGeminiDigestChain(geminiDigestChain)),
					)

					// Create a key from the prefix hash and matched UUID when no explicit key exists,
					// so provider selection can reuse the matched provider through the sticky binding.
					if sessionKey == "" {
						sessionKey = h.Gemini.Sessions.DigestSessionKey(geminiPrefixHash, foundUUID)
					}
					// Recovery can proceed with its matched provider even if persisting the
					// advisory sticky association fails; the attempt already carries that identity.
					_ = h.Gemini.Sessions.BindSticky(c.Request.Context(), apiKey.GroupID, sessionKey, foundProviderID)
				} else {
					geminiSessionUUID = h.Gemini.NewID()
					// A newly assigned UUID also seeds sticky selection, allowing later
					// digest-matched requests to continue with the provider chosen for this session.
					if sessionKey == "" {
						sessionKey = h.Gemini.Sessions.DigestSessionKey(geminiPrefixHash, geminiSessionUUID)
					}
				}
			}
		}
	}

	request := execution.Request{
		Hints:       requeststate.ExecutionHintsFromContext(c.Request.Context()),
		Routing:     requeststate.RoutingStateFromContext(c.Request.Context()),
		Route:       groupMappingRoutePlan,
		UserID:      authSubject.UserID,
		Concurrency: authSubject.Concurrency,
		Stream:      stream,
		Body:        original, AttemptBody: body,
		Model: reqModel,
		Funding: execution.FundingState{
			Key:          apiKey,
			Subscription: subscription,
		},
		SessionHash: sessionKey,
		Text: execution.TextState{
			Protocol: protocol.ProtocolGeminiGenerateContent, Platform: EffectiveAPIKeyPlatform(c, apiKey),
			ForwardModel:       modelName,
			Action:             action,
			UseDigestFallback:  useDigestFallback,
			DigestChain:        geminiDigestChain,
			PrefixHash:         geminiPrefixHash,
			SessionUUID:        geminiSessionUUID,
			MatchedDigestChain: matchedDigestChain,
			SignatureState:     requeststate.GeminiSignatureState{BoundProviderID: sessionBoundProviderID},
			Mapping:            groupMapping,
		},
	}
	output := &MessagesOutput{
		ResponseSink:  NewResponseSink(c),
		HTTP:          c,
		Log:           reqLog,
		StreamStarted: &in.started,
		Concurrency:   geminiConcurrency,
	}
	if imageIntent.Infer && h.Gemini.Images != nil && h.Gemini.Images.ImageOptions != nil && h.Gemini.Images.ImageOptions.Enabled {
		output.AcquireImage = acquireImage
	}
	// The bound executor is responsible for terminal client output. This admission
	// adapter discards its result and error after supplying synchronous HTTP output.
	_, _ = h.executor.Execute(c.Request.Context(), request, output)
}

// ParseGeminiModelAction separates the model from its action after trimming
// the path. Colon syntax wins over the compatible slash form; missing or
// malformed separators return a path error, while action validity is left to
// downstream execution.
func ParseGeminiModelAction(rest string) (model string, action string, err error) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", &GeminiPathParseError{"missing path"}
	}

	// Standard syntax: {model}:{action}.
	if i := strings.Index(rest, ":"); i > 0 && i < len(rest)-1 {
		return rest[:i], rest[i+1:], nil
	}

	// Slash syntax accepts clients using a path action. Keep it after the colon
	// branch so an input containing both separators follows the native delimiter.
	if i := strings.Index(rest, "/"); i > 0 && i < len(rest)-1 {
		return rest[:i], rest[i+1:], nil
	}

	return "", "", &GeminiPathParseError{"invalid model action path"}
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

// TruncateGeminiDigestChain limits a diagnostic chain to its first fifty bytes
// plus an ellipsis. Shorter values pass through unchanged; the result is a log
// label and is not used for session matching.
func TruncateGeminiDigestChain(chain string) string {
	if len(chain) <= 50 {
		return chain
	}
	// Retain a bounded diagnostic prefix while lookup continues using the full chain.
	return chain[:50] + "..."
}

// GeminiShortPrefix returns at most n leading bytes for a diagnostic label.
// Nonpositive n or a short value returns the original string; truncation does
// not validate UTF-8 character boundaries.
func GeminiShortPrefix(value string, n int) string {
	if n <= 0 || len(value) <= n {
		return value
	}
	// This diagnostic limit counts bytes, so callers choose ASCII identity labels.
	return value[:n]
}

// geminiGroupID dereferences a group identity, using zero when no group is
// bound. Digest lookup receives that zero value for an ungrouped key rather
// than dereferencing a missing pointer.
func geminiGroupID(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}

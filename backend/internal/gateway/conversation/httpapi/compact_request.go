package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	openaierrors "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// compact_request.go normalizes unary and native compaction at text admission.

// IsBareOpenAIResponsesPath matches Responses endpoints without subpaths such as /compact.
// Body-triggered compact promotion applies here; /responses/{id}/... subpaths keep their own handling.
// Nil request data returns false. Surrounding whitespace and trailing slashes
// are removed before matching the supported versioned, unversioned, and Codex aliases.
func IsBareOpenAIResponsesPath(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	normalizedPath := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	switch normalizedPath {
	case gatewayhttp.EndpointResponses, "/responses", "/backend-api/codex/responses":
		return true
	default:
		return false
	}
}

// IsOpenAIRemoteCompactionV2Request reports native streaming compaction intent
// from body fields. A boolean true stream and an input item whose type is
// compaction_trigger both need to be present. Missing, false, and nonboolean
// stream values cannot qualify, even when a trigger is present.
//
// HTTP handling separately limits this recognition to bare Responses paths and
// installs negotiation state afterward. The field queries do not establish that
// the complete body is valid JSON, so structural validation remains a separate
// caller step. Beta-header values do not participate in this body decision.
func IsOpenAIRemoteCompactionV2Request(body []byte) bool {
	stream, valid := gatewayhttp.ParseOpenAICompatibleStream(body)
	return valid && stream && protocolopenai.HasCompactionTriggerInInput(body)
}

// normalizeOpenAIResponsesCompactRequest selects streaming Responses for native
// V2 and the Compact bridge for other body triggers. It returns the normalized
// body; false means an error response was written and the caller must stop.
// Callers supply a request-bearing context and logger. Existing Compact paths
// use the unary codec, while body promotion is limited to bare Responses paths.
//
// Trigger ordering is normalized before deciding native V2; an ordering error
// is logged and leaves the body available for the remaining decision. Legacy
// promotion changes the path and saves session and streaming intent before
// fields are removed. A later codec failure can therefore leave those markers
// already installed, but writes a bad-request response and returns false so
// the caller never forwards that incomplete preparation.
func (h *TextHandler) normalizeOpenAIResponsesCompactRequest(c *gin.Context, reqLog *zap.Logger, body []byte) ([]byte, bool) {
	isCompactRequest := gatewayhttp.IsOpenAIResponsesCompactPath(c)
	if !isCompactRequest && IsBareOpenAIResponsesPath(c) && protocolopenai.HasCompactionTriggerInInput(body) {
		if normalized, changed, err := protocolopenai.NormalizeCompactionTriggerInputOrder(body); err != nil {
			// Trigger ordering is a compatibility preparation step. Keep the captured
			// body on failure so native recognition or Compact validation can still handle its input.
			reqLog.Warn("codex.remote_compact.trigger_order_normalization_failed", zap.Error(err))
		} else if changed {
			body = normalized
		}
		if IsOpenAIRemoteCompactionV2Request(body) {
			// Native V2 stays on Responses and needs its outbound beta feature.
			// Record negotiation here before ordinary forwarding builds the upstream headers.
			gatewayhttp.MarkOpenAINativeCompactionV2(c)
			return body, true
		}
		// Legacy promotion chooses the unary endpoint while retaining client stream
		// intent separately, allowing output to bridge the result after stream is removed from input.
		c.Request.URL.Path = strings.TrimRight(c.Request.URL.Path, "/") + "/compact"
		isCompactRequest = true
		clientStream := gjson.GetBytes(body, "stream").Bool()
		if clientStream {
			gatewayhttp.MarkOpenAICompactClientStream(c)
		}
		reqLog.Info("codex.remote_compact.detected_body_signal", zap.Bool("client_stream", clientStream))
	}
	if !isCompactRequest {
		return body, true
	}
	if compactSeed := strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()); compactSeed != "" {
		// The unary codec removes prompt_cache_key. Save its session seed first
		// so later upstream request construction can still select this client-supplied identity.
		c.Set(gatewayhttp.OpenAICompactSessionSeedKey, compactSeed)
	}
	normalizedCompactBody, normalizedCompact, compactErr := openaierrors.NormalizeOpenAICompactRequestBody(body)
	if compactErr != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to normalize compact request body")
		return nil, false
	}
	if normalizedCompact {
		body = normalizedCompactBody
	}
	return body, true
}

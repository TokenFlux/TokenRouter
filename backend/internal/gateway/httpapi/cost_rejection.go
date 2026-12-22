package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// cost_rejection.go renders local admission errors across text and image routes.

// WriteAPICostRejectedError renders an APICostGuard rejection in the inbound
// client protocol and marks the request locally limited so failover terminates.
func WriteAPICostRejectedError(c *gin.Context, source protocol.ProtocolID, err error) {
	if IsResponseCommitted(c) {
		return
	}
	status, code, msg, _ := BillingErrorDetails(err)
	if status < http.StatusInternalServerError {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	}
	rejection, detailed := errors.AsType[*admission.APICostRejection](err)
	if source == protocol.ProtocolGeminiGenerateContent {
		if !detailed {
			WriteGoogleError(c, status, msg)
			return
		}
		// Google reserves error.code for the HTTP number. Keep the canonical
		// ErrorInfo reason and the exact gateway code in its string metadata.
		body, _ := json.Marshal(gin.H{"error": gin.H{
			"code": status, "message": msg, "status": httpx.HTTPStatusToGoogleStatus(status),
			"details": []gin.H{{
				"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
				"reason": strings.ToUpper(code), "domain": "tokenrouter",
				"metadata": gin.H{"code": code},
			}},
		}})
		writeGoogleErrorBody(c, status, body)
		return
	}
	errType := apiCostErrorType(status)
	if source == protocol.ProtocolImagesGenerations || source == protocol.ProtocolImagesEdits {
		// An earlier attempt can have committed HTTP 200 with JSON whitespace.
		// Only actual SSE commitment changes the error framing.
		if WriteImageError(c, &ImageErrorResponse{Status: status, Type: errType, Code: code, Message: msg}) {
			MarkResponseCommitted(c)
		}
		return
	}
	if source == protocol.ProtocolAnthropicMessages {
		var reason string
		if detailed {
			reason = rejection.Code
		}
		DefaultOpenAIErrorOutput().writeAnthropicStreamingErrorWithCode(c, status, errType, reason, msg, c.Writer.Written())
	} else {
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, errType, code, msg, c.Writer.Written(), false)
	}
	MarkResponseCommitted(c)
}

// apiCostErrorType classifies preflight failures for HTTP and WS clients.
func apiCostErrorType(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusForbidden:
		return "billing_error"
	case http.StatusServiceUnavailable:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayaudio "github.com/TokenFlux/TokenRouter/internal/gateway/audio"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// handler.go validates HTTP voice operations before dispatch.

// Handler owns the HTTP entry and its selected provider exchanges.
type Handler struct {
	gatewayhttp.Operation

	Voice func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, string, []byte, string) (*gatewayexecution.Observation, error)
}

func (h *Handler) GrokVoice(c *gin.Context, endpoint string) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok || access.Group == nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusNotFound, "not_found_error", "Voice API is not supported for this platform")
		return
	}
	if !h.Dependencies.Ensure(c, nil) {
		return
	}
	if f := h.FundingFailure(c, false); f != nil {
		if f.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(f.RetryAfter))
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, f.Status, f.Code, f.Message)
		return
	}
	body, err := ReadGrokVoiceBody(c)
	if err != nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", err.Error())
		return
	}
	contentType := c.GetHeader("Content-Type")
	trimmedType := strings.ToLower(strings.TrimSpace(contentType))
	if len(body) > 0 && (endpoint == "tts" || trimmedType == "" || strings.HasPrefix(trimmedType, "application/json")) {
		if err := wirejson.ValidateRequestObject(body); err != nil {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
			return
		}
	}
	if endpoint == "tts" {
		subject, _ := authctx.GetAuthSubjectFromContext(c)
		log := gatewayhttp.RequestLogger(c, "handler.openai_gateway.grok_voice", zap.String("endpoint", endpoint))
		auditBody := body
		// Present extracted TTS text to the Chat moderation protocol. If extraction
		// or object encoding supplies no replacement, moderation receives the original bytes.
		if input := gatewayaudio.TTSInputText(body); input != "" {
			if b, err := json.Marshal(struct {
				Messages []map[string]string `json:"messages"` // extracted TTS audit message
			}{Messages: []map[string]string{{"role": "user", "content": input}}}); err == nil {
				auditBody = b
			}
		}
		if h.moderateVoice(c, log, subject, auditBody) {
			return
		}
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/json"
	}
	log := gatewayhttp.RequestLogger(c, "handler.openai_gateway.grok_voice", zap.String("endpoint", endpoint))
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	p := &grokVoiceAdapter{h: h, c: c, apiKey: access, subscription: subscription, reqLog: log}
	request := gatewayaudio.VoiceRequest{Endpoint: endpoint, Body: body, ContentType: contentType}
	if f := gatewayaudio.RunVoice(c.Request.Context(), request, p); f != nil {
		if last, ok := errors.AsType[*failover.UpstreamFailoverError](f.Last); ok {
			h.Resources.HandleFailoverExhausted(c, last, false)
		} else if f.NoProviders {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 503, "api_error", "No available Grok providers")
		}
	}
}

func (h *Handler) moderateVoice(c *gin.Context, log *zap.Logger, _ authctx.AuthSubject, body []byte) bool {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subject, _ := authctx.GetAuthSubjectFromContext(c)
	decision := h.Moderate(c, log, key, subject, moderation.ContentModerationProtocolOpenAIChat, "grok-4.5", body)
	if decision == nil || !decision.Blocked {
		return false
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, gatewayhttp.ContentModerationStatus(decision), gatewayhttp.ContentModerationErrorCode(decision), decision.Message)
	return true
}

// ReadGrokVoiceBody reads the request body and returns its bytes or read
// error. A missing body is accepted for GET and DELETE; other methods require
// one, and syntactically valid JSON objects with duplicate or case-ambiguous
// fields fail with wirejson.RequestFieldError. The HTTP caller supplies any
// size restriction and owns request cleanup.
func ReadGrokVoiceBody(c *gin.Context) ([]byte, error) {
	if c == nil || c.Request == nil {
		return nil, errors.New("request body is required")
	}
	if c.Request.Body == nil {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodDelete {
			return nil, nil
		}
		return nil, errors.New("request body is required")
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	if err := gatewayhttp.RejectAmbiguousJSONObject(c.Request.Context(), body); err != nil {
		return nil, err
	}
	return body, nil
}

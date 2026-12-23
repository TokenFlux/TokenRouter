package httpapi

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/inference"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// handler.go admits stateless JSON inference requests once before provider selection.

// Handler keeps independent exchanges for vectors and standalone Alpha search.
type Handler struct {
	Policy             gatewayhttp.ClientPolicy
	Diagnoser          routing.ModelAvailabilityDiagnoser
	ReplaceModelInBody func([]byte, string) []byte
	RecordSwitch       func()

	gatewayhttp.Operation
	ForwardEmbeddings  func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, string) (*gatewayexecution.Observation, error)
	ForwardAlphaSearch func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, ...egress.TLSFingerprintRouterMatchResult) (*gatewayexecution.Observation, error)
}

type request struct {
	h              *Handler
	c              *gin.Context
	apiKey         *apikey.APIKey
	subscription   *billing.UserSubscription
	groupMapping   routing.GroupMappingResult
	requestedModel string
	userID         int64
	concurrency    int
	started        time.Time
	reqLog         *zap.Logger
	streamStarted  bool
	sessionHash    string
	name           string
	selection      *gatewaycapture.SelectionResult
}

type (
	embeddingRequest struct{ *request }
	alphaRequest     struct {
		*request
		originalBody []byte
	}
)

// Embeddings retains the original body for a fresh model rewrite on each attempt.
func (h *Handler) Embeddings(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()
	req := &request{h: h, c: c, name: "embeddings"}
	req.started = time.Now()
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 401, "authentication_error", "Invalid API key")
		return
	}
	body, ok := req.prepare(key, false)
	if !ok {
		return
	}
	release, ok := req.acquireUser()
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if !req.funded() {
		return
	}
	p := &embeddingRequest{request: req}
	p.renderFailure(inference.Run(c.Request.Context(), body, h.MaxSwitches, p))
}

// AlphaSearch maps the body once and retains the admitted payload for billing.
func (h *Handler) AlphaSearch(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()
	req := &request{h: h, c: c, name: "alpha_search"}
	defer gatewayhttp.RecoverOutput(c, &req.streamStarted)
	gatewayhttp.SetOpenAIClientTransport(c, gatewayhttp.OpenAIClientTransportHTTP)
	req.started = time.Now()
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok || key.Group == nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 401, "authentication_error", "Invalid API key")
		return
	}
	body, ok := req.prepare(key, true)
	if !ok {
		return
	}

	forward := body
	if req.groupMapping.Mapped {
		forward = h.ReplaceModelInBody(body, req.groupMapping.MappedModel)
	}
	release, ok := req.acquireUser()
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if !req.funded() {
		return
	}
	req.sessionHash = gatewayhttp.GenerateOpenAISessionHashWithFallback(c, nil, strings.TrimSpace(gjson.GetBytes(body, "id").String()))
	p := &alphaRequest{request: req, originalBody: body}
	p.renderFailure(inference.Run(c.Request.Context(), forward, h.MaxSwitches, p))
}

func (p *request) prepare(access *apikey.APIKey, trimModel bool) ([]byte, bool) {
	h, c := p.h, p.c

	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 500, "api_error", "User context not found")
		return nil, false
	}
	log := gatewayhttp.RequestLogger(c, "handler.openai_gateway."+p.name, zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID))
	if !h.Dependencies.Ensure(c, log) {
		return nil, false
	}
	body, ok := gatewayhttp.ReadOperationBody(c, gatewayhttp.DefaultOpenAIErrorOutput().WriteError)
	if !ok {
		return nil, false
	}
	if err := wirejson.ValidateRequestObject(body); err != nil {
		gatewayhttp.LogRequestBodyParseFailure(log, body, nil)
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
		return nil, false
	}
	model, ok := requeststate.RequiredModel(body, trimModel)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 400, "invalid_request_error", "model is required")
		return nil, false
	}
	log = log.With(zap.String("model", model))
	gatewayhttp.ObserveOperationRequest(c, model, false, true)
	_, mapping := h.Plan(c, access, model, true)

	p.subscription, _ = gatewayhttp.SubscriptionFromContext(c)
	p.apiKey = access
	p.requestedModel = model
	p.userID = subject.UserID
	p.concurrency = subject.Concurrency
	p.reqLog = log
	p.groupMapping = mapping
	return body, true
}

func (p *request) acquireUser() (func(), bool) {
	c := p.c
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(p.started).Milliseconds())
	return p.h.AcquireUser(c, p.userID, p.concurrency, false, &p.streamStarted, p.reqLog)
}

func (p *request) funded() bool {
	c := p.c
	if f := p.h.FundingFailure(c, false); f != nil {
		p.reqLog.Info("openai_"+p.name+".billing_check_failed", zap.Error(f.Err))
		if f.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(f.RetryAfter))
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, f.Status, f.Code, f.Message)
		return false
	}
	return true
}

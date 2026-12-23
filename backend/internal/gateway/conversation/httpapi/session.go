package httpapi

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// session.go owns immutable request input, group state and the current provider attempt.

type textSession struct {
	repairs        *upstream.RepairBudget
	source         protocol.ProtocolID
	promptCacheKey string
	switchCount    int

	nativeClientDisconnect bool

	action            string
	geminiConcurrency *gatewayhttp.ConcurrencyHelper
	acquireImage      func() bool

	signatureState        requeststate.GeminiSignatureState
	cleanNativeSignatures bool

	sessionAttempts *scheduler.SessionAttempts

	bindings     AttemptBindings
	c            *gin.Context
	apiKey       *apikey.APIKey
	subject      authctx.AuthSubject
	subscription *billing.UserSubscription
	reqLog       *zap.Logger

	body, forwardBody, sessionHashBody                                       []byte
	reqModel, forwardModel, sessionHash, previousResponseID, requestPlatform string

	reqStream, nativeCompactionV2, requireCompact bool
	streamStarted                                 *bool

	responsesCodexClient, responsesImageIntent bool
	groupMapping                               routing.GroupMappingResult
	routingStart                               time.Time
	requiredCapability                         providercore.OpenAIEndpointCapability

	selection           *gatewaycapture.SelectionResult
	provider            *gatewaycapture.ExecutionProvider
	providerReleaseFunc func()

	result                  *execution.Observation
	writerSizeBeforeForward int
	cyberPolicyHandled      bool

	requestPayloadHash    string // cached HashUsageRequestPayload(body)
	hasRequestPayloadHash bool   // whether requestPayloadHash is populated

	passthroughFailoverState  openAIPassthroughFailoverState
	reportedFailureProviderID int64
}

func (b *textSession) Context() context.Context { return b.c.Request.Context() }

// CanAttempt reports whether the HTTP request remains available for provider
// replay. It delegates cancellation/disconnection checks to
// attemptsupport.OpenAIRequestAllowsFailoverReplay. The separate RetryReady operation owns
// output-size permission after a forwarding failure.
func (b *textSession) CanAttempt() bool {
	return attemptsupport.OpenAIRequestAllowsFailoverReplay(b.c)
}

func (b *textSession) payloadHash() string {
	if !b.hasRequestPayloadHash {
		b.requestPayloadHash = billing.HashUsageRequestPayload(b.body)
		b.hasRequestPayloadHash = true
	}
	return b.requestPayloadHash
}

func (b *textSession) prepareForwardBody(admitted []byte) {
	b.forwardBody = admitted
	if b.source != protocol.ProtocolGeminiGenerateContent && b.groupMapping.Mapped && b.bindings.Forward.ReplaceModelInBody != nil {
		b.forwardBody = b.bindings.Forward.ReplaceModelInBody(admitted, b.groupMapping.MappedModel)
	}
}

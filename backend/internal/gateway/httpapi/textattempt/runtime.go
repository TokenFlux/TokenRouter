package textattempt

import (
	"context"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// runtime.go owns immutable request input, group state and the current provider attempt.

type textSession struct {
	source         protocol.ProtocolID
	promptCacheKey string
	switchCount    int

	nativeResult *forwardcore.MessagesResult

	action            string
	geminiConcurrency *gatewayhttp.ConcurrencyHelper
	acquireImage      func() bool

	useDigestFallback                                                          bool
	geminiDigestChain, geminiPrefixHash, geminiSessionUUID, matchedDigestChain string

	signatureState        requeststate.GeminiSignatureState
	cleanNativeSignatures bool

	sessionAttempts *scheduler.SessionAttempts

	bindings     Bindings
	c            *gin.Context
	apiKey       *apikey.APIKey
	subject      authctx.AuthSubject
	subscription *billing.UserSubscription
	reqLog       *zap.Logger

	body, forwardBody, sessionHashBody                                       []byte
	reqModel, forwardModel, sessionHash, previousResponseID, requestPlatform string

	reqStream, nativeCompactionV2, legacyCompact, requireCompact bool
	streamStarted                                                *bool

	selectionCtx       context.Context
	groupMapping       routing.GroupMappingResult
	routingStart       time.Time
	requiredCapability providercore.OpenAIEndpointCapability

	selection           *gatewaycapture.SelectionResult
	provider            *gatewaycapture.ExecutionProvider
	providerReleaseFunc func()

	result                            *forwardcore.OpenAIResult
	writerSizeBeforeForward           int
	cyberPolicyHandled, wroteFallback bool

	requestPayloadHash    string // cached HashUsageRequestPayload(body)
	hasRequestPayloadHash bool   // whether requestPayloadHash is populated

	passthroughFailoverState  openAIPassthroughFailoverState
	reportedFailureProviderID int64
}

// Runtime borrows application services and creates a fresh session per request.
type Runtime struct{ bindings Bindings }

func New(b Bindings) *Runtime {
	if b.Support == nil {
		b.Support = &attemptsupport.Support{}
	}
	return &Runtime{bindings: b}
}

func (r *Runtime) Open(ctx context.Context, in execution.Request, sink upstream.OutputSink) (textflow.Ports, error) {
	output, ok := sink.(*gatewayhttp.TextOutput)
	if !ok || output.HTTP == nil {
		return nil, errors.New("text execution requires its HTTP output adapter")
	}
	output.HTTP.Request = output.HTTP.Request.WithContext(ctx)
	// The admitted body is immutable. Rebuild provider-specific bytes from
	// this snapshot on every attempt, even after a failed conversion.
	base := textSession{
		bindings: r.bindings,
		c:        output.HTTP,
		apiKey:   apikey.CopyAPIKey(in.Funding.Key),
		subject: authctx.AuthSubject{
			UserID:      in.UserID,
			Concurrency: in.Concurrency,
		},
		subscription:       in.Funding.Subscription,
		reqLog:             output.Log,
		body:               in.Body,
		forwardBody:        in.AttemptBody,
		sessionHashBody:    in.Text.SessionHashBody,
		reqModel:           in.Model,
		forwardModel:       in.Text.ForwardModel,
		sessionHash:        in.SessionHash,
		previousResponseID: in.Text.PreviousResponseID,
		requestPlatform:    in.Text.Platform,
		reqStream:          in.Stream,
		nativeCompactionV2: in.Text.NativeCompactionV2,
		legacyCompact:      in.Text.LegacyCompact,
		requireCompact:     in.Text.RequireCompact,
		streamStarted:      output.StreamStarted,
		selectionCtx:       in.Text.SelectionContext,
		groupMapping:       in.Text.Mapping,
		routingStart:       in.Text.RoutingStart,
		requiredCapability: in.Text.RequiredCapability,
	}
	base.acquireImage = output.AcquireImage
	base.source = in.Text.Protocol
	base.promptCacheKey = in.Text.PromptCacheKey
	if base.forwardBody == nil {
		base.forwardBody = base.body
	}
	if base.forwardModel == "" {
		base.forwardModel = base.groupMapping.MappedModel
	}
	switch base.source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions:
		base.prepareForwardBody(base.forwardBody)
	case protocol.ProtocolGeminiGenerateContent:
		base.geminiConcurrency = output.Concurrency
		base.action = in.Text.Action
		base.useDigestFallback = in.Text.UseDigestFallback
		base.geminiDigestChain, base.geminiPrefixHash = in.Text.DigestChain, in.Text.PrefixHash
		base.geminiSessionUUID, base.matchedDigestChain = in.Text.SessionUUID, in.Text.MatchedDigestChain
		base.signatureState = in.Text.SignatureState
	}
	if base.forwardModel == "" {
		base.forwardModel = base.reqModel
	}
	if base.streamStarted == nil {
		base.streamStarted = new(bool)
	}
	return &base, nil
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

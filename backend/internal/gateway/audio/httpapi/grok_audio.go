package httpapi

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayaudio "github.com/TokenFlux/TokenRouter/internal/gateway/audio"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// grok_audio.go keeps provider selection and billing evidence for this audio request.

// grokVoiceAdapter retains HTTP funding and provider selection for Voice
// completion.
type grokVoiceAdapter struct {
	h      *Handler       // shared HTTP handler
	c      *gin.Context   // active HTTP request
	apiKey *apikey.APIKey // authenticated caller key
	// subscription is captured for this Voice request and can be nil for
	// balance funding; completion receives the same optional funding choice.
	subscription *billing.UserSubscription // optional request funding subscription
	reqLog       *zap.Logger               // request diagnostic logger
	// selection is replaced by SelectVoice. Later operations require a
	// successful selection and use its provider rather than snapshot arguments.
	selection *gatewaycapture.SelectionResult
}

// SelectVoice selects a Grok provider using grok-4.5 as the scheduling model.
// It saves the execution target and returns false for absent
// selection/provider, with the error retained for Voice orchestration.
func (p *grokVoiceAdapter) SelectVoice(ctx context.Context, excluded map[int64]struct{}) (providercore.ProviderSnapshot, bool, error) {
	selected, _, err := p.h.Common.Selection.SelectProviderWithSchedulerForCapability(ctx, p.apiKey.GroupID, "", "", "grok-4.5", excluded, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityTextGeneration, false, false, capability.PlatformGrok)
	p.selection = selected
	if selected == nil || selected.Provider == nil {
		return providercore.ProviderSnapshot{}, false, err
	}
	return gatewaycapture.ExecutionSnapshot(selected.Provider), true, err
}

// AcquireVoice acquires or waits for the saved Voice selection's provider
// slot. It uses the active HTTP request and ignores supplied context/snapshot
// arguments, so callers first complete successful SelectVoice execution.
func (p *grokVoiceAdapter) AcquireVoice(_ context.Context, _ providercore.ProviderSnapshot) (func(), bool) {
	var started bool
	return p.h.Common.Support.AcquireResponsesProviderSlot(p.c, p.apiKey.GroupID, "", p.selection, false, &started, p.reqLog)
}

// ForwardVoice passes the original observation through to synchronous
// capture. Replay requires affirmative provider evidence even on a write error.
func (p *grokVoiceAdapter) ForwardVoice(ctx context.Context, _ providercore.ProviderSnapshot, request gatewayaudio.VoiceRequest) gatewayaudio.VoiceOutcome {
	ctx = telemetry.WithRequestProvider(ctx, p.selection.Provider.Record.ID, providercore.UpstreamRequestIDHeaderName(p.selection.Provider.View()))
	result, err := p.h.Voice(ctx, p.c, p.selection.Provider, request.Endpoint, request.Body, request.ContentType)
	outcome := gatewayaudio.VoiceOutcome{Result: result, Err: err}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		outcome.RetryNext = failure.ShouldRetryNextProvider()
	}
	return outcome
}

// CompleteVoice freezes mode, usage and billing identity before submission.
func (p *grokVoiceAdapter) CompleteVoice(_ context.Context, _ providercore.ProviderSnapshot, request gatewayaudio.VoiceRequest, result *gatewayexecution.Observation) {
	p.h.RecordAudioUsage(p.c, p.apiKey, p.selection.Provider, p.subscription, request.Endpoint, request.Body, result)
}

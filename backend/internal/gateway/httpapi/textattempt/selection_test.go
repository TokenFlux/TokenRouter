package textattempt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestHandleGeminiGroupModelUnsupportedError_FiltersAllowlistAndKeepsEffort
// checks that native Gemini rejection presentation filters AvailableModels
// through the group's routing allowlist while keeping effort guidance.
func TestHandleGeminiGroupModelUnsupportedError_FiltersAllowlistAndKeepsEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-hydrogen:generateContent", nil)
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{
		ID: 1,
		Group: &routing.Group{
			ID: 59,
			RoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: routing.BillingModelSourceRequested,
				AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"},
			},
		},
	})

	err := fmt.Errorf("wrap: %w", &routing.GroupModelUnsupportedError{
		Platform:         "gemini",
		RequestedModel:   "gemini-4-hydrogen",
		SupportedEfforts: []string{"low", "high"},
		AvailableModels:  []string{"gemini-4-neon", "gemini-4-neon-high"},
	})
	s := &textSession{source: protocol.ProtocolGeminiGenerateContent, c: c, reqLog: zap.NewNop(), streamStarted: new(bool)}
	s.SelectionFailure(err, 0, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), `The current group does not support the requested model \"gemini-4-hydrogen\" without a supported reasoning effort. Supported reasoning efforts: low, high. Available models: gemini-4-neon`)
	require.NotContains(t, rec.Body.String(), "gemini-4-neon-high")
}

// TestTextSession_SelectResponsesPreservesRequestContextAndScopesImageMarkers
// verifies that HTTP Responses selection runs on the single active request
// context populated by admission, conversation.Executor, and Begin, while
// attaching Responses image-selection markers only to the derived selection
// context without leaking them back onto c.Request.Context().
func TestTextSession_SelectResponsesPreservesRequestContextAndScopesImageMarkers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	lease := &scheduler.Lease{}
	baseCtx := scheduler.WithRequestLease(t.Context(), lease)
	baseCtx = requeststate.WithGuardianParentAffinity(baseCtx, requeststate.GuardianParentAffinity{CurrentSessionHash: "parent-session-hash"})
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(baseCtx)

	groupID := int64(77)
	routingCtx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), &routing.Group{ID: groupID}), protocol.ProtocolOpenAIResponses)
	hints := requeststate.ExecutionHints{
		ProxyQuarantineBypass:  true,
		SessionIsolationSource: "openai",
		SessionIsolationHash:   "explicit-session",
	}

	var observedCtx context.Context
	rt := New(Bindings{
		Sessions: SessionPorts{
			StickyProviderID: func(context.Context, *int64, string) int64 { return 901 },
		},
		Selection: SelectionPorts{
			SelectText: func(ctx context.Context, _ selection.TextRequest) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
				observedCtx = ctx
				return nil, scheduler.PlatformDecision{}, errors.New("stop-after-select")
			},
		},
	})

	attemptBody := []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation","model":"canvas-1"},{"type":"image_generation","model":"anim-1","output_format":"gif"}]}`)
	started := false
	sink := &gatewayhttp.TextOutput{
		ResponseSink:  gatewayhttp.ResponseSink{Writer: c.Writer},
		HTTP:          c,
		Log:           zap.NewNop(),
		StreamStarted: &started,
	}
	req := execution.Request{
		Hints:       hints,
		Routing:     requeststate.RoutingStateFromContext(routingCtx),
		Model:       "gpt-5.4",
		Body:        attemptBody,
		AttemptBody: attemptBody,
		SessionHash: "child-session-hash",
		Funding:     execution.FundingState{Key: &apikey.APIKey{ID: 12, GroupID: &groupID}},
		Text: execution.TextState{
			Protocol:             protocol.ProtocolOpenAIResponses,
			ResponsesCodexClient: true,
			ResponsesImageIntent: true,
		},
	}

	_, _ = conversation.NewExecutor(rt, conversation.Options{}).Execute(baseCtx, req, sink)
	require.NotNil(t, observedCtx)

	// Single-tree context values must all arrive at SelectText.
	require.Same(t, lease, scheduler.RequestLease(observedCtx))
	affinity, ok := requeststate.GuardianParentAffinityFromContext(observedCtx)
	require.True(t, ok)
	require.Equal(t, "parent-session-hash", affinity.CurrentSessionHash)

	gotHints := requeststate.ExecutionHintsFromContext(observedCtx)
	require.True(t, gotHints.ProxyQuarantineBypass)
	require.Equal(t, "openai", gotHints.SessionIsolationSource)
	require.Equal(t, "explicit-session", gotHints.SessionIsolationHash)
	require.True(t, gotHints.OpenAIImageGenerationIntent)

	stickyID, hasSticky := requeststate.PrefetchedStickyProviderIDFromContext(observedCtx)
	require.True(t, hasSticky)
	require.Equal(t, int64(901), stickyID)
	stickyGroup, hasStickyGroup := requeststate.PrefetchedStickyGroupIDFromContext(observedCtx)
	require.True(t, hasStickyGroup)
	require.Equal(t, groupID, stickyGroup)

	gotGroup, hasGroup := requeststate.GroupFromContext(observedCtx)
	require.True(t, hasGroup)
	require.Equal(t, groupID, gotGroup.ID)
	gotProto, hasProto := requeststate.ClientProtocolFromContext(observedCtx)
	require.True(t, hasProto)
	require.Equal(t, protocol.ProtocolOpenAIResponses, gotProto)

	// Responses image-selection markers must be attached for selection only.
	imgSel := gatewayimage.ResponsesImageSelectionFromContext(observedCtx)
	require.Equal(t, []string{"canvas-1", "anim-1"}, imgSel.Models)
	require.Equal(t, []string{"anim-1"}, imgSel.GIFModels)
	require.True(t, imgSel.Codex)

	require.False(t, requeststate.OpenAIImageGenerationIntentFromContext(c.Request.Context()))
	require.Empty(t, gatewayimage.ResponsesImageSelectionFromContext(c.Request.Context()).Models)
	require.False(t, gatewayimage.ResponsesImageSelectionFromContext(c.Request.Context()).Codex)
}

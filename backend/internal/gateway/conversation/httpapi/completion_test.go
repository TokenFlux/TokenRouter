package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// completion_test.go checks that textSession.Complete submits the live request
// context so completion.SubmitTask hands off the request-scoped CostHoldHandle
// before the deferred RequestLifetime cleanup executes on handler return.

// TestTextSession_CompleteHandsOffCostHoldBeforeHandlerExit attaches a cost
// hold via RequestLifetime.BeginRequest, queues completion on a busy worker
// pool, invokes the deferred cleanup to simulate handler exit, and asserts the
// hold stays active until the worker finishes recording usage.
func TestTextSession_CompleteHandsOffCostHoldBeforeHandlerExit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		native bool
	}{
		{name: "compatible", native: false},
		{name: "native", native: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			reqCtx := context.WithValue(t.Context(), telemetry.RequestID, "req-cost-hold")
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(reqCtx)

			var lifetime gatewayhttp.RequestLifetime
			done, accepted := lifetime.BeginRequest(c, "anthropic")
			require.True(t, accepted)

			handle, ok := requeststate.CostHoldHandleFromContext(c.Request.Context())
			require.True(t, ok)

			var released atomic.Int32
			handle.Replace(c.Request.Context(), func(context.Context) { released.Add(1) })

			pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{
				WorkerCount: 1,
				QueueSize:   4,
			})
			pool.Start()
			workerBusy := make(chan struct{})
			unblock := make(chan struct{})
			var unblockOnce sync.Once
			releaseWorker := func() { unblockOnce.Do(func() { close(unblock) }) }
			t.Cleanup(func() {
				releaseWorker()
				_ = pool.StopContext(context.Background())
			})
			require.Equal(t, completion.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
				close(workerBusy)
				<-unblock
			}))
			<-workerBusy

			logs, funds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
			recording := testkit.NewRecording(logs, funds, nil, true)
			recorder := completion.NewRecorder(recording.Dependencies, recording.Options)
			groupID := int64(2)
			key := &apikey.APIKey{
				ID:      20,
				UserID:  30,
				User:    &identity.User{ID: 30, Balance: 15},
				GroupID: &groupID,
				Group:   &routing.Group{ID: groupID, Status: routing.StatusActive, RateMultiplier: 1},
			}
			target := &gatewayprovider.ExecutionProvider{
				Record: provider.Record{
					ID:           40,
					Platform:     capability.PlatformOpenAI,
					Type:         capability.ProviderTypeAPIKey,
					LoadLocation: time.LoadLocation,
				},
			}
			session := &textSession{
				source: protocol.ProtocolAnthropicMessages,
				bindings: AttemptBindings{
					Recorder: recorder,
					Support: &gatewayhttp.AttemptResources{
						Submission: gatewayhttp.NewCompletionSubmission(pool, true),
					},
				},
				c:        c,
				apiKey:   key,
				subject:  authctx.AuthSubject{UserID: 30},
				provider: target,
				reqModel: "gpt-4o",
				body:     []byte(`{"model":"gpt-4o"}`),
			}
			if tc.native {
				session.result = gatewayexchange.NativeTextResult(&gatewayexecution.NativeResult{
					RequestID:     "up-native",
					Model:         "gpt-4o",
					UpstreamModel: "gpt-4o",
					Usage:         protocol.TokenUsage{InputTokens: 5, OutputTokens: 3},
					Duration:      time.Second,
				}, "/v1/messages")
			} else {
				session.result = &gatewayexecution.Observation{
					RequestID:     "up-compat",
					ModelIdentity: gatewayexecution.ModelIdentity{Model: "gpt-4o", UpstreamModel: "gpt-4o"},
					Usage:         openai.ForwardUsage{InputTokens: 5, OutputTokens: 3},
					Duration:      time.Second,
				}
			}

			session.Complete()
			require.Zero(t, released.Load(), "hold must remain active while completion is queued")

			// Simulate HTTP handler exit calling defer done().
			done()
			require.Zero(t, released.Load(), "handler cleanup must not release a handed-off cost hold")

			releaseWorker()
			require.NoError(t, pool.StopContext(context.Background()))
			require.Equal(t, 1, logs.Calls)
			require.Equal(t, int32(1), released.Load(), "worker must release the cost hold once completion finishes")
		})
	}
}

// TestTextSession_NativeGeminiImageMandatoryAndChatPayloadHash verifies that
// native Gemini image output flows through observeResult so SubmitImages uses
// Mandatory inline fallback when the pool is full, and that Chat Completions
// passes RequestPayloadHash to completion capture.
func TestTextSession_NativeGeminiImageMandatoryAndChatPayloadHash(t *testing.T) {
	t.Run("native gemini image output is submitted as mandatory", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		reqCtx := context.WithValue(t.Context(), telemetry.RequestID, "req-gemini-img")
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash-image:generateContent", nil).WithContext(reqCtx)

		pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{
			WorkerCount:    1,
			QueueSize:      1,
			OverflowPolicy: "drop",
		})
		pool.Start()
		busy := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(func() {
			unblock()
			_ = pool.StopContext(context.Background())
		})
		require.Equal(t, completion.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
			close(busy)
			<-release
		}))
		<-busy
		require.Equal(t, completion.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {}))

		logs, funds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
		recording := testkit.NewRecording(logs, funds, nil, true)
		recording.Dependencies.Effects = &completionCaptureEffects{}
		recorder := completion.NewRecorder(recording.Dependencies, recording.Options)
		groupID := int64(2)
		body := []byte(`{"contents":[{"parts":[{"text":"draw a cat"}]}]}`)
		session := &textSession{
			source: protocol.ProtocolGeminiGenerateContent,
			action: "generateContent",
			bindings: AttemptBindings{
				Recorder: recorder,
				Support:  &gatewayhttp.AttemptResources{Submission: gatewayhttp.NewCompletionSubmission(pool, true)},
				Forward: ForwardPorts{
					Exchange: func(ctx context.Context, _ *gin.Context, target *gatewayprovider.ExecutionProvider, in gatewayexchange.TextExchange) (*gatewayexecution.Observation, error) {
						require.NotNil(t, in.NativeGemini)
						native, err := in.NativeGemini(ctx, target)
						return gatewayexchange.NativeTextResult(native, "/v1beta/models/gemini-2.5-flash-image:generateContent"), err
					},
					ForwardGeminiNative: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, string, string, bool, []byte) (*gatewayexecution.NativeResult, error) {
						return &gatewayexecution.NativeResult{
							RequestID:     "up-img",
							Model:         "gemini-2.5-flash-image",
							UpstreamModel: "gemini-2.5-flash-image",
							ImageCount:    2,
							Usage:         protocol.TokenUsage{InputTokens: 4, OutputTokens: 1},
							Duration:      time.Second,
						}, nil
					},
				},
			},
			c:            c,
			apiKey:       &apikey.APIKey{ID: 20, UserID: 30, User: &identity.User{ID: 30, Balance: 15}, GroupID: &groupID, Group: &routing.Group{ID: groupID, Status: routing.StatusActive, RateMultiplier: 1}},
			subscription: &billing.UserSubscription{ID: 50, Plan: &billing.SubscriptionPlan{GroupIDs: []int64{groupID}}},
			subject:      authctx.AuthSubject{UserID: 30},
			provider:     &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 40, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey, LoadLocation: time.LoadLocation}},
			reqModel:     "gemini-2.5-flash-image",
			forwardModel: "gemini-2.5-flash-image",
			body:         body,
			forwardBody:  body,
		}

		outcome := session.forwardGemini(c.Request.Context())
		require.NoError(t, outcome.Err)
		require.True(t, outcome.Completion != conversation.NoCompletion)
		require.True(t, outcome.Attempt.ObservedImages > 0)

		// Pool is full with drop policy; because ImageCount == 2, SubmitImages
		// runs the mandatory inline fallback synchronously before returning.
		session.Complete()
		require.Equal(t, 1, logs.Calls)
		require.Equal(t, 2, logs.LastLog.ImageCount)
		require.NotNil(t, funds.LastCmd)
		require.Equal(t, billing.HashUsageRequestPayload(body), funds.LastCmd.RequestPayloadHash)
	})

	t.Run("chat completions passes request payload hash", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		reqCtx := context.WithValue(t.Context(), telemetry.RequestID, "req-chat-hash")
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(reqCtx)

		logs, funds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
		recording := testkit.NewRecording(logs, funds, nil, true)
		recording.Dependencies.Effects = &completionCaptureEffects{}
		recorder := completion.NewRecorder(recording.Dependencies, recording.Options)
		groupID := int64(2)
		body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`)
		session := &textSession{
			source: protocol.ProtocolOpenAIChatCompletions,
			bindings: AttemptBindings{
				Recorder: recorder,
				Support:  &gatewayhttp.AttemptResources{Submission: gatewayhttp.NewCompletionSubmission(nil, true)},
			},
			c:            c,
			apiKey:       &apikey.APIKey{ID: 20, UserID: 30, User: &identity.User{ID: 30, Balance: 15}, GroupID: &groupID, Group: &routing.Group{ID: groupID, Status: routing.StatusActive, RateMultiplier: 1}},
			subscription: &billing.UserSubscription{ID: 50, Plan: &billing.SubscriptionPlan{GroupIDs: []int64{groupID}}},
			subject:      authctx.AuthSubject{UserID: 30},
			provider:     &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 40, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, LoadLocation: time.LoadLocation}},
			reqModel:     "gpt-4o",
			body:         body,
			result: &gatewayexecution.Observation{
				RequestID:     "up-chat",
				ModelIdentity: gatewayexecution.ModelIdentity{Model: "gpt-4o", UpstreamModel: "gpt-4o"},
				Usage:         openai.ForwardUsage{InputTokens: 3, OutputTokens: 2},
				Duration:      time.Second,
			},
		}
		session.Complete()
		require.Equal(t, 1, logs.Calls)
		require.NotNil(t, funds.LastCmd)
		require.Equal(t, billing.HashUsageRequestPayload(body), funds.LastCmd.RequestPayloadHash)
	})
}

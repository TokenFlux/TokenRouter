package textattempt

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
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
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
			handle.SetHolds(c.Request.Context(), map[string]func(context.Context){
				"balance": func(context.Context) { released.Add(1) },
			})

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
				bindings: Bindings{
					Recorder:       recorder,
					NativeRecorder: recorder,
					Support: &attemptsupport.Support{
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
				session.nativeResult = &gatewayexecution.NativeResult{
					RequestID:     "up-native",
					Model:         "gpt-4o",
					UpstreamModel: "gpt-4o",
					Usage:         protocol.TokenUsage{InputTokens: 5, OutputTokens: 3},
					Duration:      time.Second,
				}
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

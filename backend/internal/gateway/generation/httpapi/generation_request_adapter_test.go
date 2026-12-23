package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	gatewayvideo "github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// TestEndImagesAfterHeartbeatRecordsFailure exhausts provider selection after
// an earlier admission, header or body heartbeat committed HTTP 200. Final
// failure keeps one SSE error and a failed request lifecycle, while cancellation
// retains its own state.
func TestEndImagesAfterHeartbeatRecordsFailure(t *testing.T) {
	for _, heartbeat := range []string{"headers", "body", "admission"} {
		for _, canceled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/canceled_%t", heartbeat, canceled), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					var captured telemetry.RequestRecord
					ctx := telemetry.WithRequestCapture(t.Context(), telemetry.RequestRecord{RequestID: "image-test", State: "running", StartedAt: time.Now()}, func(record telemetry.RequestRecord) { captured = record })
					ctx, cancel := context.WithCancel(ctx)
					defer cancel()
					c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/images/generations", strings.NewReader("{}"))
					started := false
					switch heartbeat {
					case "headers":
						stop := gatewayhttp.StartOpenAISSEKeepalive(c, time.Second)
						time.Sleep(2 * time.Second)
						stop()
					case "body":
						stop := gatewayhttp.StartOpenAISSEKeepalive(c, time.Hour)
						stop()
						c.Header("Content-Type", "text/event-stream")
						n, err := c.Writer.Write([]byte(":\n\n"))
						require.NoError(t, err)
						gatewayhttp.RecordOpenAIStreamKeepaliveBytes(c, n)
					case "admission":
						observer := gatewayhttp.WaitObserver(c, gatewayhttp.SSEPingFormatComment, time.Second, true, &started, true)
						require.NoError(t, observer.Begin())
						require.NoError(t, observer.Heartbeat())
					}
					if canceled {
						cancel()
					}
					adapter := &generationRequestAdapter{c: c, h: &Handler{}, apiKey: &apikey.APIKey{}, requestModel: "gpt-image-2", streamStarted: &started, reqLog: zap.NewNop()}
					adapter.EndGeneration(gatewaygeneration.GenerationFailure{Stage: "empty_selection"})
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error\n"))
					if canceled {
						require.Equal(t, "running", captured.State, "request finalization still owns canceled classification")
					} else {
						require.Equal(t, "failed", captured.State)
						require.Equal(t, "stream_error", captured.ErrorCode)
					}
				})
			})
		}
	}
}

// TestImagesRetryKeepsMixedCandidatePool selects Grok and then OpenAI for one
// ordinary Images request. The second selection sees the excluded first
// provider, and usesGrok follows the current target rather than retaining the
// first platform.
func TestImagesRetryKeepsMixedCandidatePool(t *testing.T) {
	groupID := int64(12)
	calls := 0
	runtime := &Handler{SelectImages: func(_ context.Context, group *int64, _ string, model string, excluded map[int64]struct{}) (*gatewayadapter.SelectionResult, scheduler.PlatformDecision, error) {
		calls++
		require.Equal(t, groupID, *group)
		require.Equal(t, "public-image", model)
		platform := "grok"
		// The second selected target changes platform after exclusion, modeling the
		// image loop's shared candidate pool without invoking upstream execution or admission.
		if calls == 2 {
			_, ok := excluded[1]
			require.True(t, ok)
			platform = "openai"
		}
		return &gatewayadapter.SelectionResult{Provider: gatewayadapter.NewExecutionProvider(&provider.Record{ID: int64(calls), Platform: platform}), Acquired: true}, scheduler.PlatformDecision{}, nil
	}}
	parsed, err := upstream.ParseImageRequest("/v1/images/generations", "application/json", []byte(`{"model":"public-image","prompt":"draw"}`))
	require.NoError(t, err)
	adapter := &generationRequestAdapter{h: runtime, apiKey: &apikey.APIKey{GroupID: &groupID}, requestModel: "public-image", parsed: parsed}
	_, ok, err := adapter.SelectGeneration(context.Background(), nil)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, adapter.usesGrok())
	_, ok, err = adapter.SelectGeneration(context.Background(), map[int64]struct{}{1: {}})
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, adapter.usesGrok())
	require.Equal(t, 2, calls)
}

// TestCompleteGrokRecordsVideoTerminalState completes running, successful,
// failed and canceled video observations with no billable usage. Related task
// records retain parent correlation and stable billing alias, with finish
// time set for terminal states.
func TestCompleteGrokRecordsVideoTerminalState(t *testing.T) {
	for _, state := range []string{"running", "completed", "failed", "canceled"} {
		t.Run(state, func(t *testing.T) {
			var child telemetry.RequestRecord
			ctx := telemetry.WithRequestCapture(t.Context(), telemetry.RequestRecord{RequestID: "poll", APIKeyID: 1, State: "running", StartedAt: time.Now()}, func(record telemetry.RequestRecord) {
				if record.ParentRequestID != "" {
					child = record
				}
			})
			tasks := gatewayvideo.NewVideoTasks(nil, nil, gatewayvideo.VideoOptions{})
			released := 0
			target := gatewayadapter.NewExecutionProvider(&provider.Record{ID: 7, Platform: capability.PlatformGrok})
			runtime := &Handler{
				Operation: attemptsupport.Operation{Common: attemptsupport.Bindings{Support: &attemptsupport.Support{}, Selection: attemptsupport.SelectionPorts{
					BoundVideo: func(_ context.Context, _ *int64, id int64) (*gatewayadapter.SelectionResult, error) {
						require.EqualValues(t, 7, id)
						return &gatewayadapter.SelectionResult{Provider: target, Acquired: true, ReleaseFunc: func() { released++ }}, nil
					},
					ReportOpenAIProviderScheduleResult: func(*gatewayadapter.ExecutionProvider, string, bool, *int, ...error) bool { return true },
				}}},
				ForwardGrokMedia: func(_ context.Context, _ *gin.Context, got *gatewayadapter.ExecutionProvider, endpoint grok.GrokMediaEndpoint, id string, _ *upstream.ImageRequest, _ []byte, _ string) (*gatewayexecution.Observation, error) {
					require.Same(t, target, got)
					require.Equal(t, grok.GrokMediaEndpointVideoStatus, endpoint)
					require.Equal(t, "video-1", id)
					return &gatewayexecution.Observation{VideoResult: gatewayexecution.VideoResult{VideoState: state}}, nil
				},
				VideoTasks: tasks,
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/videos/video-1", nil)
			c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 1})
			c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 11})
			runtime.AccessVideo(c, grok.GrokMediaEndpointVideoStatus, "video-1", 7, zap.NewNop(), new(bool))
			require.Equal(t, 1, released)
			require.Equal(t, state, child.State)
			require.Equal(t, "poll", child.ParentRequestID)
			require.Contains(t, child.Aliases, telemetry.RequestAlias{Kind: "billing", Value: "grok-video:video-1"})
			if state == "running" {
				require.Nil(t, child.FinishedAt)
			} else {
				require.NotNil(t, child.FinishedAt)
			}
		})
	}
}

// TestGenerationCompletionKeepsDispatchThroughForwarding completes image retries
// and billable video polls through ForwardGeneration and completion capture.
// Missing or reused headers and a newer dispatch must not change the producing
// attempt or usage ID.
func TestGenerationCompletionKeepsDispatchThroughForwarding(t *testing.T) {
	for _, id := range []string{"", "reused"} {
		for _, video := range []bool{false, true} {
			var saved telemetry.RequestRecord
			root := context.WithValue(t.Context(), telemetry.RequestID, "local")
			root = telemetry.WithRequestCapture(root, telemetry.RequestRecord{RequestID: "local"}, func(r telemetry.RequestRecord) {
				if r.RequestID == "local" {
					saved = r
				}
			})
			root = telemetry.WithRequestProvider(root, 7, "X-Custom")
			headers := http.Header{"X-Custom": {id}, "X-Request-Id": {"unselected"}}
			first := telemetry.BeginRequestAttempt(root, 0)
			telemetry.ObserveRequestHeaders(first, telemetry.RequestAttemptFromContext(first), headers, 503)
			exchange := telemetry.BeginRequestAttempt(root, 0)
			ref := telemetry.RequestAttemptFromContext(exchange)
			telemetry.ObserveRequestHeaders(exchange, ref, headers, 200)
			source := &gatewayexecution.Observation{RequestAttempt: ref, ModelIdentity: gatewayexecution.ModelIdentity{Model: "model"}, ResponseID: "resp_generation", UpstreamHeaders: headers}
			platform := capability.PlatformOpenAI
			if video {
				source.VideoCount = 1
				platform = capability.PlatformGrok
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(root, http.MethodPost, "/v1/images/generations", strings.NewReader("{}"))
			runtime := &Handler{
				Operation: attemptsupport.Operation{Common: attemptsupport.Bindings{
					Forward: attemptsupport.ForwardPorts{
						MatchOpenAITLSFingerprintRouterForRequest: func(*gin.Context, *gatewayadapter.ExecutionProvider) egress.TLSFingerprintRouterMatchResult {
							return egress.TLSFingerprintRouterMatchResult{}
						},
						EnforceOpenAIClientPolicyForRequest: func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, []byte, egress.TLSFingerprintRouterMatchResult) error {
							return nil
						},
					},
				}},
				ForwardImages: func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, []byte, *upstream.ImageRequest, ...egress.TLSFingerprintRouterMatchResult) (*gatewayexecution.Observation, error) {
					return source, nil
				},
				ForwardGrokMedia: func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, grok.GrokMediaEndpoint, string, *upstream.ImageRequest, []byte, string) (*gatewayexecution.Observation, error) {
					return source, nil
				},
			}
			adapter := &generationRequestAdapter{
				h:         runtime,
				c:         c,
				grok:      video,
				selection: &gatewayadapter.SelectionResult{Provider: gatewayadapter.NewExecutionProvider(&provider.Record{ID: 7, Platform: platform})},
			}
			outcome := adapter.ForwardGeneration(root, gatewaygeneration.GenerationSelection{}, []byte("{}"))
			require.NoError(t, outcome.Err)
			require.Equal(t, ref, outcome.Result.RequestAttempt)
			// Start replacement work before capture to distinguish dispatch ownership
			// from any inference based on the selected provider's current attempt.
			newer := telemetry.BeginRequestAttempt(root, 0)
			telemetry.ObserveRequestHeaders(newer, telemetry.RequestAttemptFromContext(newer), headers, 200)
			out := capture.CaptureOpenAI(root, &capture.OpenAICapture{
				Result:   outcome.Result,
				Provider: &provider.Record{ID: 7, Extra: map[string]any{provider.ProviderExtraUpstreamRequestIDHeader: "X-Custom"}},
			})
			require.Equal(t, "failed", saved.Attempts[0].Outcome)
			require.Equal(t, "completed", saved.Attempts[1].Outcome)
			require.Equal(t, "running", saved.Attempts[2].Outcome)
			require.Nil(t, out.Result.Timings)
			if id == "" {
				require.Nil(t, out.Result.UpstreamRequestID)
			} else {
				require.Equal(t, id, *out.Result.UpstreamRequestID)
			}
			if !video {
				require.Contains(t, saved.Aliases, telemetry.RequestAlias{Kind: "response", Value: "resp_generation", Source: "response.id", ProviderID: 7, AttemptNumber: 2})
			}
		}
	}
}

// TestGenerationRequestAdapter_ReportGenerationSkipsClientCancel exercises
// failed media reports on both Grok and OpenAI providers. Client cancellation
// via context.Canceled or a canceled context must skip scheduler feedback,
// while a live-client upstream timeout still records negative feedback.
func TestGenerationRequestAdapter_ReportGenerationSkipsClientCancel(t *testing.T) {
	for _, platform := range []string{capability.PlatformGrok, capability.PlatformOpenAI} {
		t.Run(platform, func(t *testing.T) {
			reports := 0
			runtime := &Handler{Operation: attemptsupport.Operation{Common: attemptsupport.Bindings{
				Selection: attemptsupport.SelectionPorts{
					ReportOpenAIProviderScheduleResult: func(*gatewayadapter.ExecutionProvider, string, bool, *int, ...error) bool {
						reports++
						return true
					},
				},
			}}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
			adapter := &generationRequestAdapter{
				h:            runtime,
				c:            c,
				requestModel: "gpt-image-1",
				routingModel: "gpt-image-1",
				selection: &gatewayadapter.SelectionResult{
					Provider: gatewayadapter.NewExecutionProvider(&provider.Record{ID: 7, Platform: platform}),
				},
			}

			adapter.ReportGeneration(context.Background(), gatewaygeneration.GenerationSelection{}, nil, false, context.Canceled)
			require.Zero(t, reports)

			canceledCtx, cancel := context.WithCancel(context.Background())
			cancel()
			adapter.ReportGeneration(canceledCtx, gatewaygeneration.GenerationSelection{}, nil, false, context.DeadlineExceeded)
			require.Zero(t, reports)

			for _, status := range []int{400, 413, 415, 422, 451} {
				ctx := telemetry.WithRequestCapture(t.Context(), telemetry.RequestRecord{}, nil)
				ctx = telemetry.WithRequestProvider(ctx, 7, "")
				timing.ObserveResponse(timing.BeginHTTPTrace(ctx), &http.Response{StatusCode: status})
				adapter.ReportGeneration(ctx, gatewaygeneration.GenerationSelection{}, nil, false, fmt.Errorf("input rejected"))
			}
			require.Zero(t, reports)
			adapter.ReportGeneration(context.Background(), gatewaygeneration.GenerationSelection{}, nil, false, context.DeadlineExceeded)
			require.Equal(t, 1, reports)
		})
	}
}

// TestImageAdmissionReleasesSlotOnCap runs the media adapter with the selected
// provider slot already held. A denial must stop forwarding and clean it once.
func TestImageAdmissionReleasesSlotOnCap(t *testing.T) {
	ctx := t.Context()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	const endpoint = "/v1/images/generations"
	const body = `{"model":"gpt-image-2.6-flare","prompt":"A red mug","n":2,"size":"1024x1024","quality":"medium"}`
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	parsed, err := upstream.ParseImageRequest(endpoint, "application/json", []byte(body))
	require.NoError(t, err)
	prices := testkit.ResolverWithCards(t, testkit.ResolverCalculator(), []pricing.ModelPricingEntry{{Models: []string{parsed.Model}, BillingMode: pricing.BillingModeImage, PerRequestPrice: new(0.75)}})
	settings := billing.NewCostGuardSettingsRuntime(nil, nil)
	settings.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: 1, EstimateMultiplier: 1})
	rt := &Handler{
		Operation: attemptsupport.Operation{Common: attemptsupport.Bindings{Support: &attemptsupport.Support{}}},
		Prices:    prices,
		CostGuard: admission.NewAPICostGuard(nil, settings),
	}
	releases := 0
	selection := &gatewayadapter.SelectionResult{Provider: gatewayadapter.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey"}), Acquired: true, ReleaseFunc: func() { releases++ }}
	adapter := generationRequestAdapter{c: c, h: rt, apiKey: &apikey.APIKey{GroupID: testkit.GroupID()}, streamStarted: new(bool), reqLog: zap.NewNop(), parsed: parsed, selection: selection, requestModel: parsed.Model}
	release, ok := adapter.AcquireGeneration(ctx, gatewaygeneration.GenerationSelection{})
	require.False(t, ok)
	require.Nil(t, release)
	require.Equal(t, 1, releases)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "request_cost_limit_exceeded")
	require.Contains(t, rec.Body.String(), "1.50")
}

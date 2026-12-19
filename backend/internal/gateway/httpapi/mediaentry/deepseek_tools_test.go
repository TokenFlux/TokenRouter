package mediaentry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepSeekScheduleObservation captures one ReportSelection invocation recorded
// during standalone DeepSeek tool execution tests.
type deepSeekScheduleObservation struct {
	selection  *gatewayprovider.SelectionResult // captured selection metadata
	providerID int64                            // reported target provider ID
	model      string                           // reported logical tool model
	success    bool                             // reported attempt outcome
	hasTTFT    bool                             // whether a nonnil TTFT sample was supplied
}

// newDeepSeekPoolProvider constructs an active DeepSeek API-key execution
// provider configured with pool_mode and the requested same-provider retry cap.
func newDeepSeekPoolProvider(id int64, retryCount int) *gatewayprovider.ExecutionProvider {
	return gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:          id,
		Name:        "deepseek-pool",
		Platform:    capability.PlatformDeepseek,
		Type:        capability.ProviderTypeAPIKey,
		Status:      provider.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"pool_mode":             true,
			"pool_mode_retry_count": retryCount,
		},
	})
}

// newDeepSeekTestRun creates a standalone DeepSeek tool runner backed by
// in-memory selection and platform callbacks without external Redis or DB I/O.
func newDeepSeekTestRun(kind deepseek.ToolKind, groupID int64, bindings Bindings) (*deepSeekToolRun, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, kind.EndpointPath(), nil)
	bindings.Common.Support = &attemptsupport.Support{
		Submission: gatewayhttp.NewCompletionSubmission(nil, true),
	}
	stream := false
	runtime := New(bindings)
	return &deepSeekToolRun{
		h:      runtime,
		c:      c,
		kind:   kind,
		input:  gatewayhttp.AuxiliaryHTTPInput{Model: kind.LogicalModel(), Body: []byte(`{"query":"test"}`)},
		key:    &apikey.APIKey{ID: 11, GroupID: &groupID},
		log:    zap.NewNop(),
		stream: &stream,
	}, recorder
}

// TestDeepSeekToolsReportsGroupSelectionFeedbackWithoutTTFT executes served OCR
// requests for an advanced group with custom EWMA alphas and for a basic group.
// It verifies that both attempts route through ReportSelection with nil TTFT
// instead of legacy unscoped feedback so group alphas and basic-group isolation apply.
func TestDeepSeekToolsReportsGroupSelectionFeedbackWithoutTTFT(t *testing.T) {
	customFeedback := &policy.FeedbackConfig{ErrorRateAlpha: 0.42, TtftAlpha: 0.18}
	for _, tc := range []struct {
		name     string                 // scenario label
		advanced bool                   // whether the group uses advanced scheduling
		feedback *policy.FeedbackConfig // optional group feedback alphas
	}{
		{name: "advanced_group_custom_alpha", advanced: true, feedback: customFeedback},
		{name: "basic_group_isolated", advanced: false, feedback: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations []deepSeekScheduleObservation
			legacyCalls := 0
			target := newDeepSeekPoolProvider(101, 2)
			expectedSelection := &gatewayprovider.SelectionResult{
				Provider:                  target,
				Acquired:                  true,
				AdvancedScheduler:         tc.advanced,
				AdvancedSchedulerFeedback: tc.feedback,
			}

			run, _ := newDeepSeekTestRun(deepseek.ToolOCR, 7, Bindings{
				Common: attemptsupport.Bindings{
					Selection: attemptsupport.SelectionPorts{
						SelectProviderWithSchedulerForCapability: func(
							context.Context,
							*int64,
							string,
							string,
							string,
							map[int64]struct{},
							egress.OpenAIUpstreamTransport,
							provider.OpenAIEndpointCapability,
							bool,
							bool,
							...string,
						) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
							return expectedSelection, scheduler.PlatformDecision{}, nil
						},
						ReportSelection: func(sel *gatewayprovider.SelectionResult, providerID int64, model string, success bool, ttftMs *int) {
							observations = append(observations, deepSeekScheduleObservation{
								selection:  sel,
								providerID: providerID,
								model:      model,
								success:    success,
								hasTTFT:    ttftMs != nil,
							})
						},
						ReportOpenAIProviderScheduleResult: func(*gatewayprovider.ExecutionProvider, string, bool, *int, ...error) bool {
							legacyCalls++
							return false
						},
					},
				},
				Platform: PlatformPorts{
					DeepSeekTools: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
						return deepseek.ToolResult{Served: true, OCRPages: 3}, nil
					},
				},
			})

			require.NoError(t, run.Execute(context.Background(), 3))
			require.Zero(t, legacyCalls)
			require.Len(t, observations, 1)
			require.Same(t, expectedSelection, observations[0].selection)
			require.Equal(t, int64(101), observations[0].providerID)
			require.Equal(t, "deepseek-ocr", observations[0].model)
			require.True(t, observations[0].success)
			require.False(t, observations[0].hasTTFT)
		})
	}
}

// TestDeepSeekToolsDegradedFastSwitchSkipsSameProviderPoolRetries selects a
// pool-mode provider flagged with DegradedFastSwitch and retryLimit=2 that
// fails with a retryable 503. It verifies that Execute suppresses same-provider
// retries and immediately switches to the healthy peer on the first failure.
func TestDeepSeekToolsDegradedFastSwitchSkipsSameProviderPoolRetries(t *testing.T) {
	degraded := newDeepSeekPoolProvider(201, 2)
	healthy := newDeepSeekPoolProvider(202, 2)
	var forwardProviders []int64
	switchRecords := 0

	run, _ := newDeepSeekTestRun(deepseek.ToolSearch, 9, Bindings{
		Common: attemptsupport.Bindings{
			Selection: attemptsupport.SelectionPorts{
				SelectProviderWithSchedulerForCapability: func(
					_ context.Context,
					_ *int64,
					_ string,
					_ string,
					_ string,
					excluded map[int64]struct{},
					_ egress.OpenAIUpstreamTransport,
					_ provider.OpenAIEndpointCapability,
					_ bool,
					_ bool,
					_ ...string,
				) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
					if _, skipped := excluded[201]; !skipped {
						return &gatewayprovider.SelectionResult{
							Provider:           degraded,
							Acquired:           true,
							AdvancedScheduler:  true,
							DegradedFastSwitch: true,
						}, scheduler.PlatformDecision{}, nil
					}
					return &gatewayprovider.SelectionResult{
						Provider:          healthy,
						Acquired:          true,
						AdvancedScheduler: true,
					}, scheduler.PlatformDecision{}, nil
				},
				ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {},
				RecordOpenAIProviderSwitchForSelection: func(sel *gatewayprovider.SelectionResult) {
					if sel != nil && sel.Provider != nil && sel.Provider.Record.ID == 201 {
						switchRecords++
					}
				},
			},
		},
		Platform: PlatformPorts{
			DeepSeekTools: func(_ context.Context, _ *gin.Context, selected *gatewayprovider.ExecutionProvider, _ deepseek.ToolKind, _ deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
				forwardProviders = append(forwardProviders, selected.Record.ID)
				if selected.Record.ID == 201 {
					return deepseek.ToolResult{}, &failover.UpstreamFailoverError{
						Platform:                capability.PlatformDeepseek,
						StatusCode:              http.StatusServiceUnavailable,
						RetryableOnSameProvider: true,
						SameProviderRetryDelay:  time.Millisecond,
					}
				}
				return deepseek.ToolResult{Served: true, SearchCount: 1}, nil
			},
		},
	})

	require.NoError(t, run.Execute(context.Background(), 3))
	require.Equal(t, []int64{201, 202}, forwardProviders)
	require.Equal(t, 1, switchRecords)
}

// TestDeepSeekToolsDeduplicatesPoolRetryNegativeFeedback exercises two
// same-provider pool retries on provider 301 followed by failover to provider
// 302. It verifies that API-key health failure counting runs on all three
// upstream failures while runtime scheduler feedback records only one failure.
func TestDeepSeekToolsDeduplicatesPoolRetryNegativeFeedback(t *testing.T) {
	primary := newDeepSeekPoolProvider(301, 2)
	backup := newDeepSeekPoolProvider(302, 2)
	var healthObserved []int64
	var scheduleObservations []deepSeekScheduleObservation

	run, _ := newDeepSeekTestRun(deepseek.ToolTTS, 12, Bindings{
		Common: attemptsupport.Bindings{
			Selection: attemptsupport.SelectionPorts{
				SelectProviderWithSchedulerForCapability: func(
					_ context.Context,
					_ *int64,
					_ string,
					_ string,
					_ string,
					excluded map[int64]struct{},
					_ egress.OpenAIUpstreamTransport,
					_ provider.OpenAIEndpointCapability,
					_ bool,
					_ bool,
					_ ...string,
				) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
					if _, skipped := excluded[301]; !skipped {
						return &gatewayprovider.SelectionResult{
							Provider:          primary,
							Acquired:          true,
							AdvancedScheduler: true,
						}, scheduler.PlatformDecision{}, nil
					}
					return &gatewayprovider.SelectionResult{
						Provider:          backup,
						Acquired:          true,
						AdvancedScheduler: true,
					}, scheduler.PlatformDecision{}, nil
				},
				ObserveOpenAIProviderHealthFailure: func(_ context.Context, p *gatewayprovider.ExecutionProvider, _ error) bool {
					healthObserved = append(healthObserved, p.Record.ID)
					return false
				},
				ReportSelection: func(sel *gatewayprovider.SelectionResult, providerID int64, model string, success bool, ttftMs *int) {
					scheduleObservations = append(scheduleObservations, deepSeekScheduleObservation{
						selection:  sel,
						providerID: providerID,
						model:      model,
						success:    success,
						hasTTFT:    ttftMs != nil,
					})
				},
				RecordOpenAIProviderSwitchForSelection: func(*gatewayprovider.SelectionResult) {},
			},
		},
		Platform: PlatformPorts{
			DeepSeekTools: func(_ context.Context, _ *gin.Context, selected *gatewayprovider.ExecutionProvider, _ deepseek.ToolKind, _ deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
				if selected.Record.ID == 301 {
					return deepseek.ToolResult{}, &failover.UpstreamFailoverError{
						Platform:                capability.PlatformDeepseek,
						StatusCode:              http.StatusTooManyRequests,
						RetryableOnSameProvider: true,
						SameProviderRetryDelay:  time.Millisecond,
					}
				}
				return deepseek.ToolResult{Served: true, TTSChars: 120}, nil
			},
		},
	})

	require.NoError(t, run.Execute(context.Background(), 3))
	require.Equal(t, []int64{301, 301, 301}, healthObserved)
	require.Len(t, scheduleObservations, 2)
	require.Equal(t, int64(301), scheduleObservations[0].providerID)
	require.False(t, scheduleObservations[0].success)
	require.False(t, scheduleObservations[0].hasTTFT)
	require.Equal(t, int64(302), scheduleObservations[1].providerID)
	require.True(t, scheduleObservations[1].success)
	require.False(t, scheduleObservations[1].hasTTFT)
}

// TestDeepSeekToolsSkipsNegativeFeedbackOnCanceledAndNonFailoverErrors runs a
// non-failover client/target-site rejection and a client-canceled failover
// attempt. Neither failure may record negative EWMA feedback or API-key health
// penalties against the selected DeepSeek provider.
func TestDeepSeekToolsSkipsNegativeFeedbackOnCanceledAndNonFailoverErrors(t *testing.T) {
	target := newDeepSeekPoolProvider(401, 1)
	healthCalls := 0
	scheduleCalls := 0

	makeBindings := func(forwardFn func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error)) Bindings {
		return Bindings{
			Common: attemptsupport.Bindings{
				Selection: attemptsupport.SelectionPorts{
					SelectProviderWithSchedulerForCapability: func(
						context.Context,
						*int64,
						string,
						string,
						string,
						map[int64]struct{},
						egress.OpenAIUpstreamTransport,
						provider.OpenAIEndpointCapability,
						bool,
						bool,
						...string,
					) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
						return &gatewayprovider.SelectionResult{
							Provider:          target,
							Acquired:          true,
							AdvancedScheduler: true,
						}, scheduler.PlatformDecision{}, nil
					},
					ObserveOpenAIProviderHealthFailure: func(context.Context, *gatewayprovider.ExecutionProvider, error) bool {
						healthCalls++
						return false
					},
					ReportSelection: func(*gatewayprovider.SelectionResult, int64, string, bool, *int) {
						scheduleCalls++
					},
				},
			},
			Platform: PlatformPorts{DeepSeekTools: forwardFn},
		}
	}

	nonFailoverRun, _ := newDeepSeekTestRun(deepseek.ToolFetch, 15, makeBindings(func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
		return deepseek.ToolResult{}, errors.New("target site returned 404")
	}))
	require.Error(t, nonFailoverRun.Execute(context.Background(), 2))
	require.Zero(t, healthCalls)
	require.Zero(t, scheduleCalls)

	ctx, cancel := context.WithCancel(context.Background())
	canceledRun, _ := newDeepSeekTestRun(deepseek.ToolASR, 15, makeBindings(func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error) {
		cancel()
		return deepseek.ToolResult{}, &failover.UpstreamFailoverError{
			Platform:   capability.PlatformDeepseek,
			StatusCode: http.StatusBadGateway,
		}
	}))
	canceledRun.c.Request = canceledRun.c.Request.WithContext(ctx)
	require.Error(t, canceledRun.Execute(ctx, 2))
	require.Zero(t, healthCalls)
	require.Zero(t, scheduleCalls)
}

package openaiattempt

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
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
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// Background completion reads snapshots captured by the request before
// submission. The fixtures mutate effective key, provider, subscription, usage,
// body, and HTTP metadata while the submitted task waits in the worker queue,
// then drain the pool to check the recording and settlement input still
// reflects the captured request values.

// completionAttempt exposes group switching and completion capture for
// protocol-specific fixtures.
type completionAttempt interface {
	// Complete captures the current result and submits a usage-recording
	// task. A nil result returns before using recorder or submission
	// bindings. The test can mutate source state after capture and before
	// the queued worker executes that task.
	Complete()
	// TryGroupFallback attempts the fixture's configured destination before
	// completion capture. Its handled and retry flags let tests verify the
	// effective key and mapping were replaced before invoking the
	// protocol-specific Complete operation.
	TryGroupFallback(error) (bool, bool)
}

// completionCaptureEffects retains settlement input delivered by the deferred
// recording task.
type completionCaptureEffects struct {
	// input stores the last settlement argument by taking its parameter
	// address. It remains nil until the recording task invokes Settled for
	// this fixture.
	input *completion.SettlementInput
}

// syncCyberTasks runs dispatched Cyber policy callbacks inline and counts
// admitted tasks for payload-hash assertions.
type syncCyberTasks struct {
	calls int // observed moderationflow.Tasks.Go invocations
}

// TestCompletionCaptureBeforeSubmission captures each text protocol after group
// fallback and mutates live inputs while the submitted task waits in the worker
// queue. It checks saved identity, funding, usage, mappings, reasoning,
// endpoints, and image observations survive until deferred recording for
// ordinary, partial, and typed-nil quota fixtures.
func TestCompletionCaptureBeforeSubmission(t *testing.T) {
	for _, entry := range []struct {
		name     string              // text protocol scenario label
		endpoint string              // incoming text endpoint path
		protocol protocol.ProtocolID // request client protocol identity
	}{
		{"responses", "/v1/responses", protocol.ProtocolOpenAIResponses},
		{"chat", "/v1/chat/completions", protocol.ProtocolOpenAIChatCompletions},
		{"messages", "/v1/messages", protocol.ProtocolAnthropicMessages},
	} {
		t.Run(entry.name, func(t *testing.T) {
			for _, mode := range []string{"ordinary", "partial", "typed nil quota"} {
				t.Run(mode, func(t *testing.T) {
					ctx := context.WithValue(context.Background(), telemetry.RequestID, "local-before")
					ctx = requeststate.WithClientProtocol(ctx, entry.protocol)
					ctx = requeststate.WithRequestedReasoningEffort(ctx, "medium")
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, entry.endpoint, nil).WithContext(ctx)
					c.Request.Header.Set("User-Agent", "capture-agent")
					c.Request.Header.Set("X-Session-Id", "session-before")
					c.Request.RemoteAddr = "198.51.100.9:4567"
					targetGroup := int64(2)
					original := &apikey.APIKey{ID: 10, GroupID: new(int64(1)), Group: &routing.Group{ID: 1, FallbackGroupIDOnInvalidRequest: &targetGroup}}
					key := &apikey.APIKey{
						ID: 20, UserID: 30, User: &identity.User{ID: 30, Balance: 15}, GroupID: &targetGroup,
						Group: &routing.Group{ID: 2, Status: routing.StatusActive, RateMultiplier: 1.25, AllowedProtocols: []protocol.ProtocolID{entry.protocol}},
					}
					sub := &billing.UserSubscription{ID: 50, Plan: &billing.SubscriptionPlan{GroupIDs: []int64{2}, GroupRateMultipliers: map[int64]float64{2: 1.5}}}
					providerRate := 1.75
					target := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 40, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, RateMultiplier: &providerRate, LoadLocation: time.LoadLocation}}
					result := &forward.OpenAIResult{
						RequestID: "upstream-before", Model: "gpt-4o", UpstreamModel: "gpt-4o", UpstreamEndpoint: "/v1/responses",
						Usage: openai.ForwardUsage{InputTokens: 10, OutputTokens: 6}, Duration: time.Second,
						ImageCount: 1, ImageOutputSizes: []string{"1K"}, ImageSizeBreakdown: map[string]int{"1K": 1},
					}
					if mode == "partial" {
						result.ClientDisconnect = true
						result.NativeUsage = &protocol.TokenUsage{InputTokens: 10, OutputTokens: 6}
					}
					logs, funds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
					effects := &completionCaptureEffects{}
					recording := testkit.NewRecording(logs, funds, nil, true)
					recording.Dependencies.Effects = effects
					nowCalls := 0
					recording.Options.Now = func() time.Time {
						nowCalls++
						return time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
					}
					pool := completion.NewUsageRecordWorkerPoolWithOptions(completion.UsageRecordWorkerPoolOptions{
						WorkerCount: 1,
						QueueSize:   4,
					})
					workerHeld := make(chan struct{})
					releaseWorker := make(chan struct{})
					var releaseOnce sync.Once
					unblockWorker := func() { releaseOnce.Do(func() { close(releaseWorker) }) }
					t.Cleanup(func() {
						unblockWorker()
						_ = pool.StopContext(context.Background())
					})
					require.Equal(t, completion.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
						close(workerHeld)
						<-releaseWorker
					}))
					<-workerHeld

					support := &Support{
						Submission: gatewayhttp.NewCompletionSubmission(pool, true),
					}
					if mode == "typed nil quota" {
						var quota *apikey.APIKeyService
						support.Quota = quota
					}
					mapping := routing.GroupMappingResult{Mapped: true, MappedModel: "gpt-4o", PricingConfigID: 60, BillingModelSource: "group_mapped"}
					runtime := New(Bindings{
						Recorder: completion.NewRecorder(recording.Dependencies, recording.Options),
						Support:  support,
						Forward: ForwardPorts{
							ReplaceModelInBody: openai.ReplaceModelInBody,
						},
						Fallback: GroupFallbackPorts{
							Resolve: func(context.Context, *apikey.APIKey, int64, protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
								return key, sub, nil
							},
							Plan: func(_ context.Context, key *apikey.APIKey, requested string) routing.RoutePlan {
								return routing.Plan(routing.PlanInput{Group: key.Group, RequestedModel: requested, ClientProtocol: entry.protocol, GroupMapping: mapping})
							},
						},
					})
					base := &responsesAttemptBridge{
						bindings: runtime.bindings, c: c, apiKey: original, provider: target, result: result,
						subject: authctx.AuthSubject{UserID: 30}, reqModel: "client-model", nativeCompactionV2: true,
						body: []byte(`{"model":"client-model","reasoning":{"effort":"high"}}`),
					}
					attempt, active := newCompletionAttempt(entry.name, base)
					handled, retry := attempt.TryGroupFallback(&antigravity.PromptTooLongError{})
					require.True(t, handled)
					require.True(t, retry)
					require.Same(t, key, active.apiKey)
					if entry.name == "messages" {
						// Give the embedded bridge a
						// conflicting mapping so
						// Messages completion
						// assertions prove it captures
						// groupMappingMsg rather than
						// the shared base field.
						active.groupMapping = routing.GroupMappingResult{Mapped: true, MappedModel: "other-entry", PricingConfigID: 999}
					}
					wantHash := billing.HashUsageRequestPayload(active.body)
					if entry.name == "chat" {
						wantHash = "client:local-before"
					}
					attempt.Complete()
					require.Equal(t, uint64(1), pool.Stats().WaitingTasks)
					require.Equal(t, 1, result.ImageCount)
					require.NotNil(t, result.RequestedReasoningEffort)
					require.Equal(t, "medium", *result.RequestedReasoningEffort)
					require.Zero(t, nowCalls)
					require.Zero(t, logs.Calls)
					// Mutate the live sources while the completion task waits in the
					// worker queue so downstream assertions distinguish captured
					// snapshots from references into ongoing request state.
					key.ID, key.User.ID, key.User.Balance = 200, 300, 150
					*key.GroupID, key.Group.RateMultiplier = 22, 9
					target.Record.ID, providerRate = 400, 9
					sub.ID, sub.Plan.GroupIDs[0], sub.Plan.GroupRateMultipliers[2] = 500, 22, 9
					result.Model, result.UpstreamModel = "changed", "changed"
					result.Usage.InputTokens, result.ImageCount = 999, 99
					result.ImageOutputSizes[0], result.ImageSizeBreakdown["1K"] = "4K", 99
					*result.RequestedReasoningEffort = "low"
					if result.NativeUsage != nil {
						result.NativeUsage.InputTokens = 999
					}
					active.body[0] = '!'
					c.Request.Header.Set("User-Agent", "changed")
					c.Request.Header.Set("X-Session-Id", "changed")
					unblockWorker()
					require.NoError(t, pool.StopContext(context.Background()))
					require.Equal(t, 1, logs.Calls)
					require.Equal(t, 1, nowCalls)
					require.NotNil(t, effects.input)
					require.Equal(t, int64(20), effects.input.APIKey.ID)
					require.Equal(t, int64(2), *effects.input.APIKey.GroupID)
					require.Equal(t, 1.25, effects.input.APIKey.Group.RateMultiplier)
					require.Equal(t, int64(30), effects.input.User.ID)
					require.Equal(t, 15.0, effects.input.User.Balance)
					require.Equal(t, int64(40), effects.input.Provider.ID)
					require.Equal(t, 1.75, effects.input.Provider.RateMultiplier)
					require.Equal(t, int64(50), effects.input.Subscription.ID)
					require.Equal(t, []int64{2}, effects.input.Subscription.Plan.GroupIDs)
					require.Equal(t, map[int64]float64{2: 1.5}, effects.input.Subscription.Plan.GroupRateMultipliers)
					require.Equal(t, mode == "typed nil quota", effects.input.QuotaUpdates)
					require.Equal(t, wantHash, funds.LastCmd.RequestPayloadHash)
					log := logs.LastLog
					require.Equal(t, "local-before", log.RequestID)
					require.Equal(t, "gpt-4o", log.Model)
					require.Equal(t, "client-model", log.RequestedModel)
					require.Equal(t, "client-model→gpt-4o", *log.ModelMappingChain)
					require.Equal(t, int64(60), *log.PricingConfigID)
					require.Equal(t, "medium", *log.RequestedReasoningEffort)
					require.Equal(t, 10, log.InputTokens)
					require.Equal(t, 6, log.OutputTokens)
					require.Equal(t, 1, log.ImageCount)
					require.Equal(t, map[string]int{"1K": 1}, log.ImageSizeBreakdown)
					require.Equal(t, entry.name == "responses" && mode != "partial", log.NativeCompactionV2)
					require.Equal(t, entry.endpoint, *log.InboundEndpoint)
					require.Equal(t, "/v1/responses", *log.UpstreamEndpoint)
					require.Equal(t, "capture-agent", *log.UserAgent)
					require.Equal(t, "198.51.100.9", *log.IPAddress)
					require.Equal(t, "session-before", *log.SessionID)
				})
			}
		})
	}
}

// TestCompletionCaptureNilResultDoesNotSubmit creates each protocol attempt
// without result or submission dependencies. It checks Complete returns without
// panic, exercising the nil-result guard before any recording task can be
// submitted.
func TestCompletionCaptureNilResultDoesNotSubmit(t *testing.T) {
	for _, entry := range []string{"responses", "chat", "messages"} {
		t.Run(entry, func(t *testing.T) {
			attempt, _ := newCompletionAttempt(entry, &responsesAttemptBridge{})
			require.NotPanics(t, attempt.Complete)
		})
	}
}

// newCompletionAttempt creates the protocol fixture and returns its active base
// bridge. Chat and Messages copy the supplied base struct while retaining its
// reference fields; unknown names use the Responses base directly for the
// shared assertions.
func newCompletionAttempt(entry string, base *responsesAttemptBridge) (completionAttempt, *responsesAttemptBridge) {
	switch entry {
	case "chat":
		attempt := &openAIChatAttemptBridge{responsesAttemptBridge: *base}
		return attempt, &attempt.responsesAttemptBridge
	case "messages":
		attempt := &openAIMessageAttemptBridge{responsesAttemptBridge: *base}
		return attempt, &attempt.responsesAttemptBridge
	default:
		return base, base
	}
}

// ProviderUsed accepts provider observations without adding state to the
// settlement fixture.
func (e *completionCaptureEffects) ProviderUsed(int64) {}

// InvalidateAuth accepts invalidation observations without changing the
// settlement capture fixture.
func (e *completionCaptureEffects) InvalidateAuth(context.Context, string) {}

// Settled retains the value copy of settlement input passed to the fixture.
// Nested pointer, map, and slice fields remain the supplied references; the
// snapshot-copy assertions inspect those recorded values after the deferred
// task runs.
func (e *completionCaptureEffects) Settled(input completion.SettlementInput, _ *billing.UsageBillingApplyResult) {
	e.input = &input
}

// Go executes a nonnil dispatched Cyber callback inline and increments the
// observed task counter. It returns true so moderationflow.Runtime treats the
// synchronous fixture admission as accepted.
func (t *syncCyberTasks) Go(_ string, fn func()) bool {
	t.calls++
	if fn != nil {
		fn()
	}
	return true
}

// TestAttemptForwardSkipsAndSharesCyberPayloadHash exercises unmarked and
// Cyber-marked Forward and Complete runs across Responses, Chat, and Messages
// bridges. Unmarked attempts skip SHA-256 payload hashing during Forward (and
// completely for Chat), while Cyber-marked Responses and Messages attempts
// share one cached digest between Forward and Complete.
func TestAttemptForwardSkipsAndSharesCyberPayloadHash(t *testing.T) {
	body := []byte(`{"model":"gpt-5","input":"hello","messages":[{"role":"user","content":"hello"}]}`)
	wantHash := billing.HashUsageRequestPayload(body)

	for _, entry := range []string{"responses", "chat", "messages"} {
		t.Run("unmarked_"+entry, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			cyberTasks := &syncCyberTasks{}
			result := &forward.OpenAIResult{Model: "gpt-5", UpstreamModel: "gpt-5"}
			runtime := New(Bindings{
				Support: &Support{
					Cyber: gatewayhttp.NewBoundCyberHandler(nil, nil, moderationflow.Runtime{Tasks: cyberTasks}),
				},
				Forward: ForwardPorts{
					Forward: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte) (*forward.OpenAIResult, error) {
						return result, nil
					},
					ForwardAsChatCompletions: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, string, string, ...egress.TLSFingerprintRouterMatchResult) (*forward.OpenAIResult, error) {
						return result, nil
					},
					ForwardAsAnthropic: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, string, string, ...egress.TLSFingerprintRouterMatchResult) (*forward.OpenAIResult, error) {
						return result, nil
					},
					MatchOpenAITLSFingerprintRouterForRequest: func(*gin.Context, *gatewayprovider.ExecutionProvider) egress.TLSFingerprintRouterMatchResult {
						return egress.TLSFingerprintRouterMatchResult{}
					},
					EnforceOpenAIClientPolicyForRequest: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, egress.TLSFingerprintRouterMatchResult) error {
						return nil
					},
				},
			})
			base := &responsesAttemptBridge{
				bindings:    runtime.bindings,
				c:           c,
				apiKey:      &apikey.APIKey{ID: 1, User: &identity.User{ID: 2}},
				provider:    gatewayprovider.NewExecutionProvider(&provider.Record{ID: 3, Platform: "openai"}),
				subject:     authctx.AuthSubject{UserID: 2},
				reqModel:    "gpt-5",
				body:        body,
				forwardBody: body,
			}
			switch entry {
			case "chat":
				attempt := &openAIChatAttemptBridge{responsesAttemptBridge: *base}
				_ = attempt.Forward()
				require.Zero(t, cyberTasks.calls)
				require.False(t, attempt.hasRequestPayloadHash)
				attempt.Complete()
				require.False(t, attempt.hasRequestPayloadHash)
			case "messages":
				attempt := &openAIMessageAttemptBridge{
					responsesAttemptBridge: *base,
					mappedBodyForMessages:  func(bool, string) []byte { return body },
				}
				_ = attempt.Forward()
				require.Zero(t, cyberTasks.calls)
				require.False(t, attempt.hasRequestPayloadHash)
				attempt.Complete()
				require.True(t, attempt.hasRequestPayloadHash)
				require.Equal(t, wantHash, attempt.requestPayloadHash)
			default:
				_ = base.Forward()
				require.Zero(t, cyberTasks.calls)
				require.False(t, base.hasRequestPayloadHash)
				base.Complete()
				require.True(t, base.hasRequestPayloadHash)
				require.Equal(t, wantHash, base.requestPayloadHash)
			}
		})
	}

	for _, entry := range []struct {
		name     string              // text protocol entry label
		endpoint string              // inbound gateway endpoint path
		protocol protocol.ProtocolID // client protocol identifier
	}{
		{name: "responses", endpoint: "/v1/responses", protocol: protocol.ProtocolOpenAIResponses},
		{name: "messages", endpoint: "/v1/messages", protocol: protocol.ProtocolAnthropicMessages},
	} {
		t.Run("marked_shares_cached_digest_"+entry.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), telemetry.RequestID, "local-cyber")
			ctx = requeststate.WithClientProtocol(ctx, entry.protocol)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, entry.endpoint, nil).WithContext(ctx)
			gatewayhttp.MarkOpsCyberPolicy(c, moderationflow.Mark{
				UpstreamStatus: http.StatusForbidden,
				UpstreamInTok:  4,
				UpstreamOutTok: 2,
			})

			logs, funds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
			effects := &completionCaptureEffects{}
			recording := testkit.NewRecording(logs, funds, nil, true)
			recording.Dependencies.Effects = effects

			cyberLogs, cyberFunds := &testkit.UsageLogStore{}, &testkit.SettlementStore{}
			cyberEffects := &completionCaptureEffects{}
			cyberRecording := testkit.NewRecording(cyberLogs, cyberFunds, nil, true)
			cyberRecording.Dependencies.Effects = cyberEffects
			cyberTasks := &syncCyberTasks{}

			result := &forward.OpenAIResult{
				RequestID:     "upstream-cyber",
				Model:         "gpt-4o",
				UpstreamModel: "gpt-4o",
				Usage:         openai.ForwardUsage{InputTokens: 4, OutputTokens: 2},
			}
			forwardErr := errors.New("upstream cyber policy violation")
			runtime := New(Bindings{
				Recorder: completion.NewRecorder(recording.Dependencies, recording.Options),
				Support: &Support{
					Cyber: gatewayhttp.NewBoundCyberHandler(nil, nil, moderationflow.Runtime{
						Recorder: completion.NewRecorder(cyberRecording.Dependencies, cyberRecording.Options),
						Tasks:    cyberTasks,
					}),
				},
				Forward: ForwardPorts{
					Forward: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte) (*forward.OpenAIResult, error) {
						return result, forwardErr
					},
					ForwardAsAnthropic: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, string, string, ...egress.TLSFingerprintRouterMatchResult) (*forward.OpenAIResult, error) {
						return result, forwardErr
					},
					MatchOpenAITLSFingerprintRouterForRequest: func(*gin.Context, *gatewayprovider.ExecutionProvider) egress.TLSFingerprintRouterMatchResult {
						return egress.TLSFingerprintRouterMatchResult{}
					},
					EnforceOpenAIClientPolicyForRequest: func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte, egress.TLSFingerprintRouterMatchResult) error {
						return nil
					},
				},
			})
			groupID := int64(2)
			base := &responsesAttemptBridge{
				bindings: runtime.bindings,
				c:        c,
				apiKey: &apikey.APIKey{
					ID:      1,
					UserID:  2,
					GroupID: &groupID,
					Group:   &routing.Group{ID: groupID, Status: routing.StatusActive, RateMultiplier: 1},
					User:    &identity.User{ID: 2, Balance: 10},
				},
				provider:        gatewayprovider.NewExecutionProvider(&provider.Record{ID: 3, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, LoadLocation: time.LoadLocation}),
				subject:         authctx.AuthSubject{UserID: 2},
				reqModel:        "gpt-4o",
				body:            bytes.Clone(body),
				forwardBody:     body,
				sessionHashBody: body,
			}
			if entry.name == "messages" {
				attempt := &openAIMessageAttemptBridge{
					responsesAttemptBridge: *base,
					mappedBodyForMessages:  func(bool, string) []byte { return body },
				}
				_ = attempt.Forward()
				require.Equal(t, 1, cyberTasks.calls)
				require.True(t, attempt.cyberPolicyHandled)
				require.True(t, attempt.hasRequestPayloadHash)
				require.Equal(t, wantHash, attempt.requestPayloadHash)
				require.NotNil(t, cyberEffects.input)
				require.Equal(t, wantHash, cyberEffects.input.RequestPayloadHash)
				require.NotNil(t, cyberFunds.LastCmd)
				require.Equal(t, wantHash, cyberFunds.LastCmd.RequestPayloadHash)
				// Mutate the underlying body after Forward to prove Complete submits
				// the cached digest computed during marked Cyber recording.
				attempt.body[0] = '!'
				attempt.Complete()
			} else {
				_ = base.Forward()
				require.Equal(t, 1, cyberTasks.calls)
				require.True(t, base.cyberPolicyHandled)
				require.True(t, base.hasRequestPayloadHash)
				require.Equal(t, wantHash, base.requestPayloadHash)
				require.NotNil(t, cyberEffects.input)
				require.Equal(t, wantHash, cyberEffects.input.RequestPayloadHash)
				require.NotNil(t, cyberFunds.LastCmd)
				require.Equal(t, wantHash, cyberFunds.LastCmd.RequestPayloadHash)
				base.body[0] = '!'
				base.Complete()
			}
			require.NotNil(t, effects.input)
			require.Equal(t, wantHash, effects.input.RequestPayloadHash)
			require.NotNil(t, funds.LastCmd)
			require.Equal(t, wantHash, funds.LastCmd.RequestPayloadHash)
			require.NotNil(t, logs.LastLog)
			require.Equal(t, completion.RequestTypeCyberBlocked, logs.LastLog.RequestType)
		})
	}
}

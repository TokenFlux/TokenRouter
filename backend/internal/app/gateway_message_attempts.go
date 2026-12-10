package app

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/textattempt"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// gateway_message_attempts.go binds Messages and Gemini platform callbacks,
// cross-protocol Gemini executors, selection, admission, and completion to the
// text attempt runtime.
// Messages and Gemini attempts reuse one set of admission, selection, and
// completion dependencies. Assembly binds native platform callbacks alongside
// UnifiedTextExecutor, cross-protocol countTokens, and OpenAIRecorder so
// textattempt.Runtime owns per-attempt HTTP state, failover, and accounting.

// messageAttemptBindings supplies platform callbacks and shared admission to
// textattempt. shared is required; queue helpers are created when queue and cfg
// are present, optional executors expose their supported callbacks, and Forward
// completion uses the supplied worker submission policy.
func messageAttemptBindings(
	cooldown *provider.RetryCooldown,
	digest *session.DigestSessionStore,
	messages *gatewayhttp.MessagesExecutor,
	antigravity *gatewayhttp.AntigravityExecutor,
	gemini *gatewayhttp.GeminiExecutor,
	funding *admission.FundingAdmission,
	keys *apikey.APIKeyService,
	recorders GatewayCompletionRecorders,
	shared *messageHTTPBindings,
	rules *errorpolicy.ErrorPassthroughService,
	worker *completion.UsageRecordWorkerPool,
	queue *scheduler.UserMessageQueueService,
	cfg *config.Config, availability *gatewayModelAvailability, choices *selection.Generic,
	subscriptions *billing.SubscriptionService, cache session.GatewayCache,
	prices *billing.PriceResolver,
	costGuard *admission.ChatCostGuard,
	unified *gatewayhttp.UnifiedTextExecutor,
	auxiliary *gatewayhttp.OpenAIAuxiliary,
) textattempt.Bindings {
	var queueHelper *gatewayhttp.UserMsgQueueHelper
	if queue != nil && cfg != nil {
		// Queue pings use the configured interval as a duration in seconds.
		queueHelper = gatewayhttp.NewUserMsgQueueHelper(queue, gatewayhttp.SSEPingFormatClaude, time.Duration(cfg.Gateway.Streaming.WaitPingIntervalSeconds)*time.Second)
	}

	b := textattempt.Bindings{
		PlanRoute:       shared.bindings.PlanRoute,
		ResolveFallback: provideRuntimeGroupFallbackResolver(keys, funding, subscriptions, cache),
		Concurrency:     shared.concurrency,
		Queue:           queueHelper,
		Errors:          rules,
		Pricing:         &admission.ModelPricing{Resolver: prices},
		CostGuard:       costGuard,
		Submission: gatewayhttp.NewCompletionSubmission(
			worker,
			false,
		),
	}

	if availability != nil {
		b.Diagnoser = availability.Messages
	}

	if cfg != nil {
		b.QueueWait = cfg.Gateway.Anthropic.UserMessageQueue.WaitTimeout()
		b.QueueMode = cfg.Gateway.Anthropic.UserMessageQueue.DefaultMode
	}
	if keys != nil {
		b.Quota = keys
	}
	b.Recorder = recorders.Forward
	b.OpenAIRecorder = recorders.OpenAI
	if choices != nil {
		b.Selection.SelectProvider = choices.SelectProviderWithLoadAwareness
		b.Selection.TrackSession = choices.TrackSessionAttempt
		b.Selection.NewSessionAttempts = choices.NewSessionAttempts
		b.Selection.SingleProviderGroup = choices.IsSingleAntigravityProviderGroup
		b.Selection.ReportSchedule = choices.ReportAdvancedProviderScheduleResult
		b.Selection.IncrementRPM = choices.IncrementProviderRPM
		b.Selection.BindSticky = choices.BindStickySession
		b.Selection.CachedSession = choices.GetCachedSessionProviderID
		b.Selection.ProviderSwitched = choices.RecordAdvancedProviderSwitch
	}
	b.Selection.TempUnschedule = messageRetryCooldown(cooldown)

	if messages != nil {
		b.Forward.BedrockCompat = messages.ApplyBedrockCCCompat
		b.Forward.ForwardMessages = messages.Forward
	}
	if s := antigravity; s != nil {
		b.Forward.ForwardAntigravity = s.Forward
		b.Forward.ForwardAntigravityGemini = s.ForwardGemini
		b.Forward.WriteMappedClaudeError = s.WriteMappedClaudeError
	}
	if s := gemini; s != nil {
		b.Forward.ForwardGemini = s.Forward
		b.Forward.ForwardGeminiNative = s.ForwardNative
		if s.Runtime != nil {
			b.Forward.GeminiAttributes = s.Runtime.Attributes
		}
	}
	if unified != nil {
		b.Forward.ForwardGeminiConverted = func(
			ctx context.Context,
			c *gin.Context,
			target *gatewayadapter.ExecutionProvider,
			body []byte,
			cacheKey, clientModel, mappedModel string,
			stream bool,
		) (*forward.OpenAIResult, error) {
			return unified.GenerateContent(ctx, c, target, body, cacheKey, clientModel, mappedModel, stream)
		}
	}
	b.Forward.ForwardGeminiCountTokens = func(
		ctx context.Context,
		c *gin.Context,
		target *gatewayadapter.ExecutionProvider,
		body []byte,
		clientModel, mappedModel string,
	) error {
		return gatewayhttp.ForwardConvertedGeminiCountTokens(ctx, c, target, body, clientModel, mappedModel, messages, auxiliary)
	}
	b.Forward.SaveGeminiSession = messageDigestSave(digest)

	return b
}

// provideMessageAttemptRuntime creates the Messages attempt runtime from
// application bindings. Its required and optional dependencies follow
// messageAttemptBindings, and the runtime retains those callbacks for requests
// using the assembled instance.
func provideMessageAttemptRuntime(
	cooldown *provider.RetryCooldown,
	digest *session.DigestSessionStore,
	messages *gatewayhttp.MessagesExecutor,
	antigravity *gatewayhttp.AntigravityExecutor,
	gemini *gatewayhttp.GeminiExecutor,
	funding *admission.FundingAdmission,
	keys *apikey.APIKeyService,
	recorders GatewayCompletionRecorders,
	shared *messageHTTPBindings,
	rules *errorpolicy.ErrorPassthroughService,
	worker *completion.UsageRecordWorkerPool,
	queue *scheduler.UserMessageQueueService,
	cfg *config.Config, availability *gatewayModelAvailability, choices *selection.Generic,
	subscriptions *billing.SubscriptionService, cache session.GatewayCache,
	prices *billing.PriceResolver,
	costGuard *admission.ChatCostGuard,
	unified *gatewayhttp.UnifiedTextExecutor,
	auxiliary *gatewayhttp.OpenAIAuxiliary,
) *textattempt.Runtime {
	return textattempt.New(messageAttemptBindings(cooldown, digest, messages, antigravity, gemini, funding, keys, recorders, shared, rules, worker, queue, cfg, availability, choices, subscriptions, cache, prices, costGuard, unified, auxiliary))
}

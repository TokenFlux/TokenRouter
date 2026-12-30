package capture

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelidentity"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/contact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// completion_snapshot.go converts forwarding results and account data into
// completion snapshots.
// Completion records need model, usage, identity, and pricing observations
// after the request's mutable inputs can change. These adapters extract the
// fields used by completion and then delegate mutable result, Key, and
// provider copying to completion's snapshot helpers. Native Messages usage
// carried by an OpenAI result replaces its compatibility usage as a complete
// set, keeping cache-duration and Speed observations together.
//
// Full user summaries and lightweight forwarding results have different
// copying rules: some nested values remain borrowed until CaptureMessages or
// CaptureOpenAI calls completion.Snapshot. Callers serialize capture with
// source mutations and submit the returned worker snapshot only after capture
// is complete. Model candidate lookup uses the same provider-specific identity
// rules as usage pricing.

// CompletionModels supplies usage-pricing candidate identities to the
// completion recorder.
type CompletionModels struct{}

// ChatForwardResult transfers compatibility response observations to an OpenAI
// forwarding result with the supplied billing model. Nil input returns nil;
// nested headers and observation pointers are borrowed until later completion
// capture copies required values.
func ChatForwardResult(r *openai.CompatResponseResult, billing string) *gatewayexecution.Observation {
	if r == nil {
		return nil
	}
	return &gatewayexecution.Observation{
		RequestID:       r.RequestID,
		ResponseID:      r.ResponseID,
		UpstreamHeaders: r.UpstreamHeaders,
		Usage:           r.Usage, UsageState: r.UsageState,
		ModelIdentity:      gatewayexecution.ModelIdentity{Model: r.Model, BillingModel: billing, UpstreamModel: r.UpstreamModel, UpstreamResponseModel: r.UpstreamResponseModel},
		ConversationResult: gatewayexecution.ConversationResult{UpstreamResponseServiceTier: r.ServiceTier, ServiceTier: r.ResolvedTier, ReasoningEffort: r.ReasoningEffort},
		Stream:             r.Stream,
		Duration:           r.Duration,
		ProtocolConversion: r.ProtocolConversion,
		ClientDisconnect:   r.ClientDisconnect,
		ToolResult:         gatewayexecution.ToolResult{SearchCount: r.SearchCount},
	}
}

// Candidates delegates model and alternate identities to the shared
// usage-pricing candidate resolver.
func (CompletionModels) Candidates(model string, alternates ...string) []string {
	return modelidentity.UsageCandidates(model, alternates...)
}

// ProjectCompletionProvider extracts provider classification, multiplier,
// and quota notifications. SnapshotProvider detaches notification collections.
func ProjectCompletionProvider(v *provider.Record) *completion.ProviderSnapshot {
	if v == nil {
		return nil
	}
	out := &completion.ProviderSnapshot{
		ID:                             v.ID,
		Type:                           v.Type,
		Platform:                       v.Platform,
		RateMultiplier:                 v.BillingRateMultiplier(),
		OpenAI:                         v.IsOpenAI(),
		ResetForbiddenCounterOnSuccess: v.UsesCountedForbiddenPolicy(),
		RequiresExplicitClaudePricing:  v.RequiresExplicitClaudePricing(),
		OAuthLike:                      v.IsOpenAIOAuthLike(),
		QuotaEligible:                  v.IsAPIKeyOrBedrock(),
		HasQuotaLimit:                  v.HasAnyQuotaLimit(),
		Notification:                   provideradapter.QuotaNotification(&provider.Record{ID: v.ID, Name: v.Name, Platform: v.Platform, Type: v.Type, Extra: v.Extra}),
	}
	return completion.SnapshotProvider(out)
}

// ProjectCompletionKey captures Key identity, effective billing mode,
// rate-limit presence, and the group multiplier. Nil input returns nil;
// SnapshotKey copies optional IDs and group values, while the group uses
// time.Local and permits Fast pricing.
func ProjectCompletionKey(v *apikey.APIKey) *completion.KeySnapshot {
	if v == nil {
		return nil
	}

	policy := &apikey.APIKey{
		BillingMode: v.BillingMode,
		RateLimit5h: v.RateLimit5h,
		RateLimit1d: v.RateLimit1d,
		RateLimit7d: v.RateLimit7d,
	}
	out := &completion.KeySnapshot{
		ID:                      v.ID,
		Key:                     v.Key,
		GroupID:                 v.GroupID,
		TeamID:                  v.TeamID,
		PreferredSubscriptionID: v.PreferredSubscriptionID,
		BillingMode:             apikey.APIKeyEffectiveBillingMode(policy),
		Quota:                   v.Quota,
		HasRateLimits:           policy.HasRateLimits(),
	}
	if v.ActorUser != nil {
		out.ActorUserID = v.ActorUser.ID
		out.ActorUserPresent = true
	}
	if g := v.Group; g != nil {
		out.Group = &completion.GroupSnapshot{
			ID:             g.ID,
			RateMultiplier: g.RateMultiplier,
			Location:       time.Local,
		}
	}
	return completion.SnapshotKey(out)
}

// ProjectCompletionPayer captures payer ID and balance with a user
// notification summary. Nil input returns nil; the summary retains some user
// references until completion.Snapshot narrows and copies the notification
// inputs.
func ProjectCompletionPayer(v *identity.User) *completion.PayerSnapshot {
	if v == nil {
		return nil
	}
	return &completion.PayerSnapshot{ID: v.ID, Balance: v.Balance, Notification: completionUserSummary(v)}
}

// ProjectMessagesCompletionResult converts Messages usage, model observations,
// image metadata, and optional audio units for completion. Nil input returns
// nil; header-derived upstream IDs follow provider configuration, and
// SnapshotResult copies its supported mutable metadata before return.
func ProjectMessagesCompletionResult(v *gatewayexecution.NativeResult, a *provider.Record) *completion.Result {
	if v == nil {
		return nil
	}
	out := &completion.Result{
		RequestID:                   v.RequestID,
		Model:                       v.Model,
		UpstreamModel:               v.UpstreamModel,
		UpstreamRequestID:           usageUpstreamRequestIDPtr(a, v.UpstreamHeaders, false),
		ServiceTier:                 v.ServiceTier,
		UpstreamResponseServiceTier: v.UpstreamResponseServiceTier,
		UpstreamResponseModel:       v.UpstreamResponseModel,
		ReasoningEffort:             v.ReasoningEffort,
		RequestedReasoningEffort:    v.RequestedReasoningEffort,
		Stream:                      v.Stream,
		Duration:                    v.Duration,
		Timings:                     v.Timings,
		ProtocolConversion:          v.ProtocolConversion,
		ImageCount:                  v.ImageCount,
		ImageFrameCount:             v.ImageFrameCount,
		ImageSize:                   v.ImageSize,
		ImageInputSize:              v.ImageInputSize,
		ImageOutputSize:             v.ImageOutputSize,
		ImageOutputSizes:            v.ImageOutputSizes,
		ImageSizeSource:             v.ImageSizeSource,
		ImageSizeBreakdown:          v.ImageSizeBreakdown,
		SearchCount:                 v.SearchCount,
	}
	captureTokenEvidence(out, v.Usage.Evidence(v.UsageState, protocol.InputDisjoint), a)
	if v.AudioUsage != nil {
		out.AudioUsage = &completion.AudioUsage{Mode: v.AudioUsage.Mode, DurationOrUnits: v.AudioUsage.DurationOrUnits}
	}
	return completion.SnapshotResult(out)
}

// ProjectOpenAICompletionResult converts OpenAI forwarding observations into
// completion usage and metadata. Nil input returns nil, and header-derived
// upstream IDs are omitted for WS turns.
//
// Token evidence determines the cache layout before the snapshot is frozen.
func ProjectOpenAICompletionResult(v *gatewayexecution.Observation, a *provider.Record) *completion.Result {
	if v == nil {
		return nil
	}
	out := &completion.Result{
		RequestID:                   v.RequestID,
		ResponseID:                  v.ResponseID,
		Model:                       v.Model,
		ImageUsage:                  completionImageUsage(v),
		FixedImageTier:              v.FixedImageTier,
		BillingModel:                v.BillingModel,
		UpstreamModel:               v.UpstreamModel,
		UpstreamRequestID:           usageUpstreamRequestIDPtr(a, v.UpstreamHeaders, v.OpenAIWSMode),
		ServiceTier:                 v.ServiceTier,
		UpstreamResponseServiceTier: v.UpstreamResponseServiceTier,
		UpstreamResponseModel:       v.UpstreamResponseModel,
		ReasoningEffort:             v.ReasoningEffort,
		RequestedReasoningEffort:    v.RequestedReasoningEffort,
		Stream:                      v.Stream,
		OpenAIWSMode:                v.OpenAIWSMode,
		Duration:                    v.Duration,
		Timings:                     v.Timings,
		ProtocolConversion:          v.ProtocolConversion,
		ImageCount:                  v.ImageCount,
		ImageFrameCount:             v.ImageFrameCount,
		ImageSize:                   v.ImageSize,
		ImageInputSize:              v.ImageInputSize,
		ImageOutputSize:             v.ImageOutputSize,
		ImageOutputSizes:            v.ImageOutputSizes,
		ImageSizeSource:             v.ImageSizeSource,
		ImageSizeBreakdown:          v.ImageSizeBreakdown,
		VideoCount:                  v.VideoCount,
		VideoResolution:             v.VideoResolution,
		VideoDurationSeconds:        v.VideoDurationSeconds,
		SearchCount:                 v.SearchCount,
		WebSearchCalls:              v.WebSearchCalls,
		DeepSeekSearchCalls:         v.DeepSeekSearchCalls,
		DeepSeekFetchCalls:          v.DeepSeekFetchCalls,
		DeepSeekOCRPages:            v.DeepSeekOCRPages,
		DeepSeekTTSChars:            v.DeepSeekTTSChars,
		DeepSeekASRHours:            v.DeepSeekASRHours,
		DeepSeekToolStandalone:      v.DeepSeekToolStandalone,
	}
	captureTokenEvidence(out, v.TokenEvidence(), a)
	if v.AudioUsage != nil {
		out.AudioUsage = &completion.AudioUsage{Mode: v.AudioUsage.Mode, DurationOrUnits: v.AudioUsage.DurationOrUnits}
	}
	// Forward raw 30m and 12h counters whenever upstream supplied a lifetime
	// detail object so SettleCacheWrite can reconcile partial, missing-total,
	// or overreported splits and record administrator anomaly diagnostics.
	if details := v.Usage.CacheWriteDetails; out.Accounting == protocol.InputInclusive && details != nil {
		out.Usage.CacheCreation30mTokens = new(details.Tokens30m)
		out.Usage.CacheCreation12hTokens = new(details.Tokens12h)
	}
	return completion.SnapshotResult(out)
}

// captureTokenEvidence projects the authoritative layout once. In particular,
// server tools must not be counted in both the native and compatible views.
func captureTokenEvidence(out *completion.Result, e protocol.UsageEvidence, a *provider.Record) {
	out.Accounting = e.Accounting
	out.UsageState = e.State
	u := e.Tokens
	out.Usage = completion.TokenUsage{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens, CacheReadInputTokens: u.CacheReadInputTokens,
		CacheCreation5mTokens: u.CacheCreation5mTokens, CacheCreation1hTokens: u.CacheCreation1hTokens,
		ImageInputTokens: u.ImageInputTokens, ImageCacheReadTokens: u.ImageCacheReadTokens, ImageOutputTokens: u.ImageOutputTokens, Speed: u.Speed,
	}
	if !out.DeepSeekToolStandalone && a != nil && a.Platform == capability.PlatformDeepseek {
		out.DeepSeekSearchCalls += u.ServerToolUse.Search + u.ServerToolUse.ImageSearch
		out.DeepSeekFetchCalls += u.ServerToolUse.Fetch
	}
}

// completionUserSummary extracts user fields used when constructing payer
// notification data. Nil input returns nil; extra-email storage is copied,
// while other slices and optional scalar pointers remain borrowed until
// completion.Snapshot selects its notification fields.
func completionUserSummary(u *identity.User) *billing.UserSummary {
	if u == nil {
		return nil
	}
	out := &billing.UserSummary{
		ID:                         u.ID,
		Email:                      u.Email,
		Username:                   u.Username,
		Role:                       u.Role,
		Balance:                    u.Balance,
		FrozenBalance:              u.FrozenBalance,
		Concurrency:                u.Concurrency,
		Status:                     u.Status,
		AllowedGroups:              u.AllowedGroups,
		DisabledPublicGroups:       u.DisabledPublicGroups,
		LastActiveAt:               u.LastActiveAt,
		CreatedAt:                  u.CreatedAt,
		UpdatedAt:                  u.UpdatedAt,
		BalanceNotifyEnabled:       u.BalanceNotifyEnabled,
		BalanceNotifyThresholdType: u.BalanceNotifyThresholdType,
		BalanceNotifyThreshold:     u.BalanceNotifyThreshold,
		TotalRecharged:             u.TotalRecharged,
		RPMLimit:                   u.RPMLimit,
		APIKeyLimit:                u.APIKeyLimit,
		DeletedAt:                  u.DeletedAt,
	}
	if u.BalanceNotifyExtraEmails != nil {
		out.BalanceNotifyExtraEmails = make([]contact.Entry, len(u.BalanceNotifyExtraEmails))
		copy(out.BalanceNotifyExtraEmails, u.BalanceNotifyExtraEmails)
	}
	return out
}

// ImagesForwardResult converts a media attempt for delivery and billing using
// the supplied image count and parsed request sizes. parsed must be nonnil;
// response headers are cloned, while upstream headers and image-size
// collections remain borrowed.
func ImagesForwardResult(result upstream.AttemptResult, parsed *upstream.ImageRequest, imageCount int) *gatewayexecution.Observation {
	// A requested animation requires validated returned frames before image units
	// are billable. Token evidence remains available after a malformed GIF result.
	if parsed.Image.OutputFormat == "gif" && result.ImageFrameCount == 0 {
		imageCount = 0
	}
	return &gatewayexecution.Observation{
		RequestAttempt: result.RequestAttempt, UsageState: result.TokenState(),
		ProtocolConversion: result.ProtocolConversion,
		RequestID:          result.RequestID,
		UpstreamHeaders:    result.UpstreamHeaders,
		Usage: protocolopenai.ForwardUsage{
			InputTokens:              result.Usage.InputTokens,
			OutputTokens:             result.Usage.OutputTokens,
			CacheReadInputTokens:     result.Usage.CacheReadInputTokens,
			CacheCreationInputTokens: result.Usage.CacheCreationInputTokens,
			ImageInputTokens:         result.ImageInputTokens,
			ImageCacheReadTokens:     result.ImageCacheReadTokens,
			ImageOutputTokens:        result.Usage.ImageOutputTokens,
		},
		ModelIdentity:   gatewayexecution.ModelIdentity{Model: result.Model, UpstreamModel: result.UpstreamModel},
		Stream:          result.Stream,
		ResponseHeaders: result.UpstreamHeaders.Clone(),
		Duration:        result.Duration,
		Timings:         result.Timings,
		ImageResult:     gatewayexecution.ImageResult{ImageCount: imageCount, ImageFrameCount: result.ImageFrameCount, ImageSize: pricing.NormalizeImageBillingTierOrDefault(parsed.Image.Size), ImageInputSize: parsed.Image.Size, ImageOutputSizes: result.ImageOutputSizes},
	}
}

// completionImageUsage captures scalar evidence before the forwarding result is reused.
func completionImageUsage(v *gatewayexecution.Observation) *pricing.ImageUsage {
	if v.ImageOperation == "" || v.ImageCount <= 0 {
		return nil
	}
	image := pricing.ImageSelection(v.ImageOperation, v.FixedImageTier, v.ImageQuality, v.ServedImageQuality, v.ImageInputCount)
	return &image
}

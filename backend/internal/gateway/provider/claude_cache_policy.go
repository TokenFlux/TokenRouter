package provider

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelidentity"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// claude_cache_policy.go enforces group-level Anthropic prompt-cache
// breakpoint placement, four-breakpoint quota enforcement, and cache TTL
// rewriting across native Messages and converted OpenAI-to-Messages paths.
//
// Group policy separates two orthogonal choices: breakpoint placement
// (passthrough, converted_only, inject_if_missing, or rewrite in explicit
// block-level or top-level automatic mode) and ephemeral cache TTL rewriting
// (follow_request, 5m, or 1h). Explicit group TTL locks take precedence over
// an API Key's force_claude_1h_cache flag, while follow_request continues to
// honor per-Key 1h requests. Anthropic-compatible endpoints can also host
// passback model families such as GLM, Kimi, DeepSeek, MiniMax, and Qwen
// thinking models, so model and platform eligibility gate both breakpoint
// injection and TTL rewriting.

// AnthropicCacheOrigin identifies whether an outbound Anthropic Messages body
// originated from a native Messages client or from cross-protocol conversion.
const (
	AnthropicCacheOriginNative    AnthropicCacheOrigin = iota // native /v1/messages or /v1/messages/count_tokens
	AnthropicCacheOriginConverted                             // converted OpenAI Responses or Chat Completions
)

// AnthropicCacheOrigin classifies the client protocol origin evaluated by
// group Anthropic prompt-cache breakpoint policies.
type AnthropicCacheOrigin uint8

// AnthropicCachePolicyOptions supplies request origin, model candidates, and
// OAuth mimicry context to ApplyAnthropicCachePolicy.
type AnthropicCachePolicyOptions struct {
	// Origin distinguishes native Messages requests from cross-protocol
	// conversions so converted_only skips native Messages traffic.
	Origin AnthropicCacheOrigin
	// Models supplies ordered upstream-then-client model identifiers; the first
	// nonblank entry determines Claude model eligibility.
	Models []string
	// Resolution optionally supplies an already resolved model attribute record
	// so custom aliases with reference_model or canonical authors match Claude
	// cache eligibility without another catalog lookup.
	Resolution *modelrules.Resolution
	// ClientHadCacheControl optionally records whether the incoming request
	// carried any cache_control before OAuth mimicry injected system or tool
	// markers. Nil causes inject_if_missing to inspect the supplied body.
	ClientHadCacheControl *bool
	// PreserveMimicBlocks preserves OAuth mimicry system and tool markers when
	// rewrite policy runs in top_level mode so Claude Code mimicry stays intact.
	PreserveMimicBlocks bool
	// EnforceLimit enforces Anthropic's four-breakpoint quota even when
	// breakpoint injection does not run. Passthrough API-key paths leave this
	// false so untouched passthrough payloads stay byte-for-byte intact.
	EnforceLimit bool
}

// APIKeyForceClaude1hCache reports whether the authenticated access snapshot in
// ctx enables forced one-hour Claude prompt caching. Nil contexts and requests
// without an access snapshot return false so client cache lifetimes stay unchanged.
func APIKeyForceClaude1hCache(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	access, _ := apikey.AccessSnapshotFromContext(ctx)
	return access.ForceClaude1hCache()
}

// WithAPIKeyForceClaude1hCache binds enabled to a copied access snapshot in a
// derived context. A nil context becomes context.Background before storing the
// per-Key Claude cache-lifetime choice for downstream forwarding.
func WithAPIKeyForceClaude1hCache(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return apikey.WithForceClaude1hCache(ctx, enabled)
}

// IsClaudeCachePolicyEligible reports whether target and the ordered model
// candidates qualify for Claude prompt-cache breakpoint injection and TTL
// rewriting. Callers pass the final mapped upstream model first so alias
// redirects toward non-Claude models are evaluated against the destination model.
//
// Only Anthropic, OpenAI, and OpenCode provider platforms can carry Claude
// Messages traffic; Kimi, Zhipu, DeepSeek, and other platforms return false.
// Passback-required model families always return false even on Anthropic API
// Key relays, while strict Anthropic models, Claude-named deployments, and
// native Anthropic OAuth, Setup Token, Bedrock, or Vertex credentials qualify.
func IsClaudeCachePolicyEligible(target *ExecutionProvider, models ...string) bool {
	return IsClaudeCachePolicyEligibleWithResolution(context.Background(), target, nil, models...)
}

// IsClaudeCachePolicyEligibleWithResolution reports whether target, an optional
// resolved route, and ordered model candidates qualify for Claude prompt-cache
// breakpoint injection and TTL rewriting. When res is nil, cached capabilities
// on target or a request attribute session in ctx are consulted for the first
// nonblank model candidate before falling back to model-name inspection.
func IsClaudeCachePolicyEligibleWithResolution(
	ctx context.Context,
	target *ExecutionProvider,
	res *modelrules.Resolution,
	models ...string,
) bool {
	if target == nil {
		return false
	}
	switch target.Record.Platform {
	case capability.PlatformAnthropic, capability.PlatformOpenAI, capability.PlatformOpenCode:
	default:
		return false
	}

	primaryModel := ""
	for _, candidate := range models {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			primaryModel = trimmed
			break
		}
	}
	if res == nil {
		res = ExecutionModelResolution(ctx, target, primaryModel, nil, "anthropic_messages")
	}
	if res != nil || primaryModel != "" {
		primaryCandidates := []string(nil)
		if primaryModel != "" {
			primaryCandidates = []string{primaryModel}
		}
		switch modelidentity.ThinkingProtocolForResolution(res, primaryCandidates...) {
		case modelidentity.ThinkingProtocolAnthropicStrict:
			return true
		case modelidentity.ThinkingProtocolPassbackRequired:
			return false
		case modelidentity.ThinkingProtocolUnknown:
		}
		if res != nil && res.CanonicalAuthor == "anthropic" {
			return true
		}
		effectiveModel := modelidentity.EffectiveThinkingModel(res, primaryCandidates...)
		if strings.Contains(strings.ToLower(effectiveModel), "claude") ||
			strings.Contains(strings.ToLower(primaryModel), "claude") {
			return true
		}
	}

	// Unrecognized or custom deployment IDs still qualify on Anthropic-owned
	// OAuth, Setup Token, Bedrock, and Vertex credentials, while generic API
	// Key relays require an explicit Claude model match above because compatible
	// non-Claude endpoints share PlatformAnthropic.
	return target.View().IsAnthropicOAuthOrSetupToken() ||
		target.View().IsBedrock() ||
		(target.View().IsAnthropic() && target.Record.Type == capability.ProviderTypeServiceAccount)
}

// ResolveAnthropicCacheTTLAction returns the effective TTL rewrite action for
// ctx, target, and models: "5m", "1h", or "" when incoming TTLs stay unchanged.
// Ineligible platforms and non-Claude models always return "".
//
// Group-level explicit TTL locks (5m or 1h) take precedence over the API Key's
// force_claude_1h_cache flag so administrators can cap cache-write pricing per
// group; follow_request honors the API Key's 1h preference.
// @project-doc docs/interfaces/anthropic_upstream.md#claude_cache_ttl_policy
func ResolveAnthropicCacheTTLAction(ctx context.Context, target *ExecutionProvider, models ...string) string {
	if !IsClaudeCachePolicyEligibleWithResolution(ctx, target, nil, models...) {
		return ""
	}
	return resolveEligibleAnthropicCacheTTLAction(ctx)
}

// resolveEligibleAnthropicCacheTTLAction selects the effective TTL rewrite
// label after target and model eligibility has already been confirmed.
func resolveEligibleAnthropicCacheTTLAction(ctx context.Context) string {
	switch GroupAnthropicSettings(ctx).CacheTTLPolicy {
	case routing.GroupAnthropicCacheTTLPolicy5m:
		return routing.GroupAnthropicCacheTTLPolicy5m
	case routing.GroupAnthropicCacheTTLPolicy1h:
		return routing.GroupAnthropicCacheTTLPolicy1h
	default:
		if APIKeyForceClaude1hCache(ctx) {
			return routing.GroupAnthropicCacheTTLPolicy1h
		}
		return ""
	}
}

// ShouldForceClaude1hCache reports whether ctx, target, and models resolve to
// a forced one-hour ephemeral cache lifetime under group and API Key policy.
func ShouldForceClaude1hCache(ctx context.Context, target *ExecutionProvider, models ...string) bool {
	return ResolveAnthropicCacheTTLAction(ctx, target, models...) == routing.GroupAnthropicCacheTTLPolicy1h
}

// ApplyAnthropicCachePolicy executes group prompt-cache breakpoint placement,
// four-breakpoint limit enforcement, and ephemeral TTL rewriting on an
// outbound Anthropic Messages body. Empty payloads return unchanged;
// ineligible targets skip breakpoint injection and TTL rewriting while still
// enforcing the four-breakpoint limit when opts.EnforceLimit is true.
//
// Breakpoints are applied before EnforceCacheControlLimit so combined block
// and top-level markers stay within Anthropic's four-slot cap, followed by TTL
// normalization where 1h writes "ttl":"1h" and 5m strips explicit ttl fields
// for universal five-minute compatibility across Anthropic, Bedrock, Vertex,
// and compatible relays.
// @project-doc docs/interfaces/anthropic_upstream.md#claude_cache_ttl_policy
func ApplyAnthropicCachePolicy(
	ctx context.Context,
	target *ExecutionProvider,
	body []byte,
	opts AnthropicCachePolicyOptions,
) []byte {
	if len(body) == 0 {
		return body
	}
	if !IsClaudeCachePolicyEligibleWithResolution(ctx, target, opts.Resolution, opts.Models...) {
		if opts.EnforceLimit {
			return anthropic.EnforceCacheControlLimit(body)
		}
		return body
	}

	settings := GroupAnthropicSettings(ctx)
	ttlAction := resolveEligibleAnthropicCacheTTLAction(ctx)
	applyBreakpoints := shouldApplyAnthropicCacheBreakpoints(settings.CacheBreakpointPolicy, body, opts)

	if applyBreakpoints {
		isRewrite := settings.CacheBreakpointPolicy == routing.GroupAnthropicCacheBreakpointPolicyRewrite
		uniformTTL := ttlAction != ""
		switch settings.CacheBreakpointMode {
		case routing.GroupAnthropicCacheBreakpointModeTopLevel:
			if isRewrite {
				// Preserve OAuth mimicry system/tool anchors when OAuth mimicry
				// ran; non-mimic routes clear all block markers so only root-level
				// automatic caching remains. Under follow_request, also reset any
				// pre-existing root marker on mimic routes so mimic's 5m blocks
				// cannot precede a client-supplied 1h root marker.
				if opts.PreserveMimicBlocks {
					body = anthropic.StripMessageCacheControl(body)
					if ttlAction == "" {
						body = anthropic.StripTopLevelCacheControl(body)
					}
				} else {
					body = anthropic.StripAllBlockCacheControl(body)
				}
			}
			body = anthropic.SetTopLevelCacheControl(body)
		default:
			body = anthropic.ApplyExplicitCacheBreakpoints(body, isRewrite, uniformTTL)
		}
	}

	if applyBreakpoints || opts.EnforceLimit {
		body = anthropic.EnforceCacheControlLimit(body)
	}

	switch ttlAction {
	case routing.GroupAnthropicCacheTTLPolicy1h:
		body = anthropic.InjectAnthropicCacheControlTTL1h(body)
	case routing.GroupAnthropicCacheTTLPolicy5m:
		body = anthropic.StripEphemeralCacheControlTTL(body)
	}
	return body
}

// shouldApplyAnthropicCacheBreakpoints reports whether the group's breakpoint
// policy activates for the request origin and pre-policy marker state. Under
// inject_if_missing, a non-nil opts.ClientHadCacheControl overrides body
// inspection so OAuth mimicry markers do not mask client cache absence;
// passthrough and unrecognized policies return false.
func shouldApplyAnthropicCacheBreakpoints(policy string, body []byte, opts AnthropicCachePolicyOptions) bool {
	switch policy {
	case routing.GroupAnthropicCacheBreakpointPolicyConvertedOnly:
		return opts.Origin == AnthropicCacheOriginConverted
	case routing.GroupAnthropicCacheBreakpointPolicyInjectIfMissing:
		if opts.ClientHadCacheControl != nil {
			return !*opts.ClientHadCacheControl
		}
		return !anthropic.HasAnyCacheControl(body)
	case routing.GroupAnthropicCacheBreakpointPolicyRewrite:
		return true
	default:
		return false
	}
}

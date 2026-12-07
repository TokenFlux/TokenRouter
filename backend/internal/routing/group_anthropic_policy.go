package routing

import (
	"strings"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// group_anthropic_policy.go normalizes and validates group-level Anthropic
// Fast Mode, 1M Context, and prompt-cache policies.
//
// Each group independently governs how Anthropic Messages requests handle
// Fast Mode (speed="fast" and fast-mode-2026-02-01), 1M Context
// (context-1m-2025-08-07), prompt-cache breakpoint placement (scope and
// block-level versus top-level mode), and ephemeral cache TTL rewriting. Blank
// or malformed stored values fall back to safe defaults (filter Fast Mode,
// pass 1M Context, passthrough cache breakpoints, explicit breakpoint mode,
// and follow_request cache TTL) so runtime reads remain predictable, while
// administrative writes reject invalid inputs explicitly.

// Group Anthropic policy constants define the supported Fast Mode, 1M Context,
// prompt-cache breakpoint, breakpoint mode, and cache TTL actions validated
// during group administration and enforced on Anthropic Messages routes.
const (
	GroupAnthropicFastPolicyFollowRequest = "follow_request" // follow client and API key preference
	GroupAnthropicFastPolicyForceFast     = "force_fast"     // enable Fast Mode on supported providers
	GroupAnthropicFastPolicyFilter        = "filter"         // strip Fast Mode speed and beta token
	GroupAnthropicFastPolicyBlock         = "block"          // reject Fast Mode requests with HTTP 400

	GroupAnthropicContext1MPolicyPass   = "pass"   // pass through context-1m beta token
	GroupAnthropicContext1MPolicyFilter = "filter" // strip context-1m beta token
	GroupAnthropicContext1MPolicyBlock  = "block"  // reject context-1m requests with HTTP 400

	GroupAnthropicCacheBreakpointPolicyPassthrough     = "passthrough"       // keep incoming breakpoints untouched
	GroupAnthropicCacheBreakpointPolicyConvertedOnly   = "converted_only"    // inject breakpoints on converted OpenAI requests only
	GroupAnthropicCacheBreakpointPolicyInjectIfMissing = "inject_if_missing" // inject breakpoints when incoming request has none
	GroupAnthropicCacheBreakpointPolicyRewrite         = "rewrite"           // replace client message breakpoints with proxy breakpoints

	GroupAnthropicCacheBreakpointModeExplicit = "explicit"  // block-level breakpoints on tools, system, and messages
	GroupAnthropicCacheBreakpointModeTopLevel = "top_level" // root-level automatic cache_control marker

	GroupAnthropicCacheTTLPolicyFollowRequest = "follow_request" // follow request markers and API key 1h preference
	GroupAnthropicCacheTTLPolicy5m            = "5m"             // force all ephemeral markers to 5m lifetime
	GroupAnthropicCacheTTLPolicy1h            = "1h"             // force all ephemeral markers to 1h lifetime
)

// GroupAnthropicPolicySettings holds normalized runtime Anthropic Fast Mode,
// 1M Context, and prompt-cache policies for one routing group.
type GroupAnthropicPolicySettings struct {
	FastPolicy            string // effective group Anthropic Fast Mode policy
	Context1MPolicy       string // effective group Anthropic 1M Context policy
	CacheBreakpointPolicy string // effective group Anthropic cache breakpoint policy
	CacheBreakpointMode   string // effective group Anthropic cache breakpoint mode
	CacheTTLPolicy        string // effective group Anthropic cache TTL policy
}

// EffectiveAnthropicFastPolicy returns the group's normalized Anthropic Fast
// Mode policy. A nil group, blank value, or unrecognized stored string resolves
// to filter so runtime paths remain protected against unintended fast billing.
func (g *Group) EffectiveAnthropicFastPolicy() string {
	if g == nil {
		return GroupAnthropicFastPolicyFilter
	}
	policy, err := NormalizeGroupAnthropicFastPolicy(g.AnthropicFastPolicy)
	// Malformed stored values fall back to filter during runtime reads so a bad
	// row never opens fast billing silently; administrative writes validate first.
	if err != nil {
		return GroupAnthropicFastPolicyFilter
	}
	return policy
}

// EffectiveAnthropicContext1MPolicy returns the group's normalized Anthropic
// 1M Context policy. A nil group, blank value, or unrecognized stored string
// resolves to pass so standard 1M requests pass through by default.
func (g *Group) EffectiveAnthropicContext1MPolicy() string {
	if g == nil {
		return GroupAnthropicContext1MPolicyPass
	}
	policy, err := NormalizeGroupAnthropicContext1MPolicy(g.AnthropicContext1MPolicy)
	// Malformed stored values fall back to pass during runtime reads to match
	// the schema default; administrative writes validate inputs before saving.
	if err != nil {
		return GroupAnthropicContext1MPolicyPass
	}
	return policy
}

// EffectiveAnthropicCacheBreakpointPolicy returns the group's normalized
// Anthropic prompt-cache breakpoint policy. A nil group, blank value, or
// unrecognized stored string resolves to passthrough so client cache controls
// remain unchanged unless explicitly enabled.
func (g *Group) EffectiveAnthropicCacheBreakpointPolicy() string {
	if g == nil {
		return GroupAnthropicCacheBreakpointPolicyPassthrough
	}
	policy, err := NormalizeGroupAnthropicCacheBreakpointPolicy(g.AnthropicCacheBreakpointPolicy)
	// Malformed stored values fall back to passthrough during runtime reads so
	// unexpected rows never inject paid cache writes silently; writes validate first.
	if err != nil {
		return GroupAnthropicCacheBreakpointPolicyPassthrough
	}
	return policy
}

// EffectiveAnthropicCacheBreakpointMode returns the group's normalized
// Anthropic prompt-cache breakpoint injection mode. A nil group, blank value,
// or unrecognized stored string resolves to explicit block-level breakpoints so
// all Anthropic-compatible transports remain supported by default.
func (g *Group) EffectiveAnthropicCacheBreakpointMode() string {
	if g == nil {
		return GroupAnthropicCacheBreakpointModeExplicit
	}
	mode, err := NormalizeGroupAnthropicCacheBreakpointMode(g.AnthropicCacheBreakpointMode)
	// Malformed stored values fall back to explicit block-level mode during
	// runtime reads so incompatible upstreams do not receive top-level markers.
	if err != nil {
		return GroupAnthropicCacheBreakpointModeExplicit
	}
	return mode
}

// EffectiveAnthropicCacheTTLPolicy returns the group's normalized Anthropic
// prompt-cache TTL override policy. A nil group, blank value, or unrecognized
// stored string resolves to follow_request so runtime requests preserve their
// incoming TTLs and API Key preferences unless explicitly overridden.
func (g *Group) EffectiveAnthropicCacheTTLPolicy() string {
	if g == nil {
		return GroupAnthropicCacheTTLPolicyFollowRequest
	}
	policy, err := NormalizeGroupAnthropicCacheTTLPolicy(g.AnthropicCacheTTLPolicy)
	// Malformed stored values fall back to follow_request during runtime reads
	// so corrupt rows cannot force unexpected 1h cache-write pricing.
	if err != nil {
		return GroupAnthropicCacheTTLPolicyFollowRequest
	}
	return policy
}

// EffectiveAnthropicPolicySettings bundles the group's normalized Anthropic
// Fast Mode, 1M Context, and prompt-cache policies for gateway execution and
// marketplace evaluation. A nil group returns the safe defaults for every field.
func (g *Group) EffectiveAnthropicPolicySettings() GroupAnthropicPolicySettings {
	return GroupAnthropicPolicySettings{
		FastPolicy:            g.EffectiveAnthropicFastPolicy(),
		Context1MPolicy:       g.EffectiveAnthropicContext1MPolicy(),
		CacheBreakpointPolicy: g.EffectiveAnthropicCacheBreakpointPolicy(),
		CacheBreakpointMode:   g.EffectiveAnthropicCacheBreakpointMode(),
		CacheTTLPolicy:        g.EffectiveAnthropicCacheTTLPolicy(),
	}
}

// NormalizeGroupAnthropicFastPolicy validates and canonicalizes a group
// Anthropic Fast Mode policy. Blank input selects filter; supported values
// are follow_request, force_fast, filter, and block after trimming and lowercasing.
func NormalizeGroupAnthropicFastPolicy(raw string) (string, error) {
	policy := strings.ToLower(strings.TrimSpace(raw))
	if policy == "" {
		return GroupAnthropicFastPolicyFilter, nil
	}
	switch policy {
	case GroupAnthropicFastPolicyFollowRequest,
		GroupAnthropicFastPolicyForceFast,
		GroupAnthropicFastPolicyFilter,
		GroupAnthropicFastPolicyBlock:
		return policy, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_ANTHROPIC_FAST_POLICY",
			"invalid anthropic_fast_policy: %q",
			raw,
		)
	}
}

// NormalizeGroupAnthropicContext1MPolicy validates and canonicalizes a group
// Anthropic 1M Context policy. Blank input selects pass; supported values are
// pass, filter, and block after trimming and lowercasing.
func NormalizeGroupAnthropicContext1MPolicy(raw string) (string, error) {
	policy := strings.ToLower(strings.TrimSpace(raw))
	if policy == "" {
		return GroupAnthropicContext1MPolicyPass, nil
	}
	switch policy {
	case GroupAnthropicContext1MPolicyPass,
		GroupAnthropicContext1MPolicyFilter,
		GroupAnthropicContext1MPolicyBlock:
		return policy, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_ANTHROPIC_CONTEXT_1M_POLICY",
			"invalid anthropic_context_1m_policy: %q",
			raw,
		)
	}
}

// NormalizeGroupAnthropicCacheBreakpointPolicy validates and canonicalizes a
// group Anthropic cache breakpoint policy. Blank input selects passthrough;
// supported values are passthrough, converted_only, inject_if_missing, and
// rewrite after trimming and lowercasing.
func NormalizeGroupAnthropicCacheBreakpointPolicy(raw string) (string, error) {
	policy := strings.ToLower(strings.TrimSpace(raw))
	if policy == "" {
		return GroupAnthropicCacheBreakpointPolicyPassthrough, nil
	}
	switch policy {
	case GroupAnthropicCacheBreakpointPolicyPassthrough,
		GroupAnthropicCacheBreakpointPolicyConvertedOnly,
		GroupAnthropicCacheBreakpointPolicyInjectIfMissing,
		GroupAnthropicCacheBreakpointPolicyRewrite:
		return policy, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_ANTHROPIC_CACHE_BREAKPOINT_POLICY",
			"invalid anthropic_cache_breakpoint_policy: %q",
			raw,
		)
	}
}

// NormalizeGroupAnthropicCacheBreakpointMode validates and canonicalizes a
// group Anthropic cache breakpoint injection mode. Blank input selects
// explicit; supported values are explicit and top_level after trimming and
// lowercasing.
func NormalizeGroupAnthropicCacheBreakpointMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return GroupAnthropicCacheBreakpointModeExplicit, nil
	}
	switch mode {
	case GroupAnthropicCacheBreakpointModeExplicit,
		GroupAnthropicCacheBreakpointModeTopLevel:
		return mode, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_ANTHROPIC_CACHE_BREAKPOINT_MODE",
			"invalid anthropic_cache_breakpoint_mode: %q",
			raw,
		)
	}
}

// NormalizeGroupAnthropicCacheTTLPolicy validates and canonicalizes a group
// Anthropic cache TTL policy. Blank input selects follow_request; supported
// values are follow_request, 5m, and 1h after trimming and lowercasing.
func NormalizeGroupAnthropicCacheTTLPolicy(raw string) (string, error) {
	policy := strings.ToLower(strings.TrimSpace(raw))
	if policy == "" {
		return GroupAnthropicCacheTTLPolicyFollowRequest, nil
	}
	switch policy {
	case GroupAnthropicCacheTTLPolicyFollowRequest,
		GroupAnthropicCacheTTLPolicy5m,
		GroupAnthropicCacheTTLPolicy1h:
		return policy, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_ANTHROPIC_CACHE_TTL_POLICY",
			"invalid anthropic_cache_ttl_policy: %q",
			raw,
		)
	}
}

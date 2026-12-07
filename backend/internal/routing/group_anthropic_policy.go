package routing

import (
	"strings"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// group_anthropic_policy.go normalizes and validates group-level Anthropic
// Fast Mode and 1M Context beta policies.
//
// Each group independently governs how Anthropic Messages requests handle
// Fast Mode (speed="fast" and fast-mode-2026-02-01) and 1M Context
// (context-1m-2025-08-07). Blank or malformed stored values fall back to
// filtering Fast Mode and passing through 1M Context headers so runtime reads
// stay safe, while administrative writes reject invalid inputs explicitly.

// Group Anthropic policy constants define the supported Fast Mode and 1M
// Context actions validated during group administration and enforced on
// Anthropic Messages routes.
const (
	GroupAnthropicFastPolicyFollowRequest = "follow_request" // follow client and API key preference
	GroupAnthropicFastPolicyForceFast     = "force_fast"     // enable Fast Mode on supported providers
	GroupAnthropicFastPolicyFilter        = "filter"         // strip Fast Mode speed and beta token
	GroupAnthropicFastPolicyBlock         = "block"          // reject Fast Mode requests with HTTP 400

	GroupAnthropicContext1MPolicyPass   = "pass"   // pass through context-1m beta token
	GroupAnthropicContext1MPolicyFilter = "filter" // strip context-1m beta token
	GroupAnthropicContext1MPolicyBlock  = "block"  // reject context-1m requests with HTTP 400
)

// GroupAnthropicPolicySettings holds normalized runtime Anthropic Fast Mode
// and 1M Context policies for one routing group.
type GroupAnthropicPolicySettings struct {
	FastPolicy      string // effective group Anthropic Fast Mode policy
	Context1MPolicy string // effective group Anthropic 1M Context policy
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

// EffectiveAnthropicPolicySettings bundles the group's normalized Anthropic
// Fast Mode and 1M Context policies for gateway execution and marketplace
// tier evaluation. A nil group returns filter for Fast Mode and pass for 1M.
func (g *Group) EffectiveAnthropicPolicySettings() GroupAnthropicPolicySettings {
	return GroupAnthropicPolicySettings{
		FastPolicy:      g.EffectiveAnthropicFastPolicy(),
		Context1MPolicy: g.EffectiveAnthropicContext1MPolicy(),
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

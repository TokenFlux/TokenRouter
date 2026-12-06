package routing

import (
	"slices"
	"strings"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// group_openai_fast_policy.go resolves named group acceleration policies,
// legacy force-priority input, permitted accelerated tiers, and disallowed-tier
// actions.
//
// Group acceleration stores one named policy for request-controlled, forced, or
// disabled service tiers alongside an allowed set of accelerated tiers
// (priority and ultrafast) and the action applied when a disallowed accelerated
// tier is requested. Legacy ForceOpenAIFast input is interpreted only when the
// named policy is absent or blank. Missing allowed-tier lists default to
// priority only (or both priority and ultrafast when the policy is
// force_ultrafast) and blank disallowed actions default to downgrade, while
// explicit empty slices disallow both accelerated tiers.

// Group acceleration values govern request-tier handling, permitted accelerated
// tiers, and disallowed-tier actions for both administrative validation and
// gateway execution.
const (
	GroupOpenAIFastPolicyFollowRequest  = "follow_request"  // use the request's tier
	GroupOpenAIFastPolicyForcePriority  = "force_priority"  // request priority service
	GroupOpenAIFastPolicyForceUltrafast = "force_ultrafast" // request ultrafast service
	GroupOpenAIFastPolicyForceOff       = "force_off"       // remove accelerated tiers

	GroupOpenAIFastTierPriority  = "priority"  // canonical Fast service tier
	GroupOpenAIFastTierUltrafast = "ultrafast" // canonical Ultra Fast service tier

	GroupOpenAIFastDisallowedActionBlock     = "block"     // reject disallowed accelerated tier
	GroupOpenAIFastDisallowedActionDowngrade = "downgrade" // downgrade ultrafast to priority or strip
	GroupOpenAIFastDisallowedActionFilter    = "filter"    // strip disallowed accelerated tier
)

// GroupOpenAIFastSettings carries the normalized runtime OpenAI acceleration
// configuration for one group. Zero-valued settings leave all accelerated tiers
// permitted under follow_request and downgrade as the default disallowed action.
type GroupOpenAIFastSettings struct {
	Policy string // effective group acceleration policy
	// AllowedTiers restricts accelerated tiers when non-nil. Nil permits both
	// priority and ultrafast for unrestricted or non-OpenAI callers, while a
	// non-nil empty slice disallows both accelerated tiers.
	AllowedTiers     []string // permitted accelerated tier set
	DisallowedAction string   // action for disallowed accelerated tiers
}

// AllowsAcceleratedTier reports whether the normalized settings permit tier.
// Nil AllowedTiers permits both priority and ultrafast; non-nil slices check
// explicit membership, and non-accelerated tiers are always permitted here.
func (s GroupOpenAIFastSettings) AllowsAcceleratedTier(tier string) bool {
	if tier != GroupOpenAIFastTierPriority && tier != GroupOpenAIFastTierUltrafast {
		return true
	}
	if s.AllowedTiers == nil {
		return true
	}
	return slices.Contains(s.AllowedTiers, tier)
}

// EffectiveDisallowedAction returns the canonical action applied when a request
// selects a disallowed accelerated tier. Empty or unrecognized values default
// to downgrade so disallowed tiers remain constrained even on malformed input.
func (s GroupOpenAIFastSettings) EffectiveDisallowedAction() string {
	action, err := NormalizeGroupOpenAIFastDisallowedAction(s.DisallowedAction)
	if err != nil {
		return GroupOpenAIFastDisallowedActionDowngrade
	}
	return action
}

// DefaultGroupOpenAIFastAllowedTiers returns a fresh slice permitting Fast
// (priority) only as the default accelerated tier set for new groups.
func DefaultGroupOpenAIFastAllowedTiers() []string {
	return []string{GroupOpenAIFastTierPriority}
}

// DefaultGroupOpenAIFastAllowedTiersForPolicy returns a fresh default
// allowed-tier slice compatible with policy. force_ultrafast defaults to both
// priority and ultrafast; all other policies default to priority only.
func DefaultGroupOpenAIFastAllowedTiersForPolicy(policy string) []string {
	if policy == GroupOpenAIFastPolicyForceUltrafast {
		return []string{GroupOpenAIFastTierPriority, GroupOpenAIFastTierUltrafast}
	}
	return DefaultGroupOpenAIFastAllowedTiers()
}

// EffectiveOpenAIFastPolicy returns the named group acceleration policy, using
// ForceOpenAIFast for blank legacy records. A nil group or an invalid saved
// policy yields follow_request; request executors determine whether the
// selected provider supports the resulting tier.
// @project-doc docs/interfaces/openai_upstream.md#openai_fast_policy
func (g *Group) EffectiveOpenAIFastPolicy() string {
	if g == nil {
		return GroupOpenAIFastPolicyFollowRequest
	}
	policy, err := ResolveGroupOpenAIFastPolicyInput(&g.OpenAIFastPolicy, g.ForceOpenAIFast)
	// Malformed saved policies use request-controlled acceleration so reads can
	// proceed; administrative input validation still returns the policy error to
	// its caller.
	if err != nil {
		return GroupOpenAIFastPolicyFollowRequest
	}
	return policy
}

// EffectiveOpenAIFastAllowedTiers returns a fresh canonical slice of permitted
// accelerated tiers for the group. Nil groups, nil stored lists, and malformed
// saved entries fall back to the policy-compatible default, while an explicit
// empty slice remains empty to disallow both accelerated tiers.
func (g *Group) EffectiveOpenAIFastAllowedTiers() []string {
	if g == nil {
		return DefaultGroupOpenAIFastAllowedTiers()
	}
	policy := g.EffectiveOpenAIFastPolicy()
	if g.OpenAIFastAllowedTiers == nil {
		return DefaultGroupOpenAIFastAllowedTiersForPolicy(policy)
	}
	tiers, err := NormalizeGroupOpenAIFastAllowedTiers(g.OpenAIFastAllowedTiers)
	// Malformed saved tier lists fall back to the policy-compatible default
	// during runtime reads; administrative writes reject invalid inputs first.
	if err != nil {
		return DefaultGroupOpenAIFastAllowedTiersForPolicy(policy)
	}
	return tiers
}

// EffectiveOpenAIFastDisallowedAction returns the normalized disallowed-tier
// action for the group. A nil group, blank value, or malformed saved string
// resolves to downgrade so restricted tiers remain protected.
func (g *Group) EffectiveOpenAIFastDisallowedAction() string {
	if g == nil {
		return GroupOpenAIFastDisallowedActionDowngrade
	}
	action, err := NormalizeGroupOpenAIFastDisallowedAction(g.OpenAIFastDisallowedAction)
	// Malformed saved actions default to downgrade during reads rather than
	// silently loosening a tier restriction; administrative writes reject invalid
	// inputs before persistence.
	if err != nil {
		return GroupOpenAIFastDisallowedActionDowngrade
	}
	return action
}

// EffectiveOpenAIFastSettings bundles the group's normalized policy, allowed
// accelerated tiers, and disallowed-tier action for gateway execution and
// marketplace pricing evaluation. A nil group returns the default priority-only
// settings under follow_request and downgrade.
func (g *Group) EffectiveOpenAIFastSettings() GroupOpenAIFastSettings {
	return GroupOpenAIFastSettings{
		Policy:           g.EffectiveOpenAIFastPolicy(),
		AllowedTiers:     g.EffectiveOpenAIFastAllowedTiers(),
		DisallowedAction: g.EffectiveOpenAIFastDisallowedAction(),
	}
}

// ResolveGroupOpenAIFastPolicyInput validates a supplied policy and resolves
// blank input from the legacy boolean. Values are trimmed but case-sensitive;
// legacy true selects force_priority, and legacy false selects follow_request.
func ResolveGroupOpenAIFastPolicyInput(raw *string, legacyForce bool) (string, error) {
	// Older inputs express acceleration as a boolean. Translate that input when
	// the named choice is absent so a supplied named policy takes precedence.
	if raw == nil || strings.TrimSpace(*raw) == "" {
		if legacyForce {
			return GroupOpenAIFastPolicyForcePriority, nil
		}
		return GroupOpenAIFastPolicyFollowRequest, nil
	}
	policy := strings.TrimSpace(*raw)
	switch policy {
	case GroupOpenAIFastPolicyFollowRequest, GroupOpenAIFastPolicyForcePriority, GroupOpenAIFastPolicyForceUltrafast, GroupOpenAIFastPolicyForceOff:
		return policy, nil
	default:
		return "", infraerrors.Newf(infraerrors.Category(400), "INVALID_OPENAI_FAST_POLICY", "invalid openai_fast_policy: %q", policy)
	}
}

// NormalizeGroupOpenAIFastAllowedTiers validates and canonicalizes a group's
// permitted accelerated tiers. Nil input selects the default priority-only set;
// non-nil empty input stays a non-nil empty slice. Entries are trimmed,
// lowercased, deduplicated, and ordered as priority then ultrafast, accepting
// "fast" as an alias for "priority" and rejecting any unsupported tier name.
func NormalizeGroupOpenAIFastAllowedTiers(raw []string) ([]string, error) {
	if raw == nil {
		return DefaultGroupOpenAIFastAllowedTiers(), nil
	}
	var allowPriority, allowUltrafast bool
	for _, entry := range raw {
		normalized := strings.ToLower(strings.TrimSpace(entry))
		switch normalized {
		case GroupOpenAIFastTierPriority, "fast":
			allowPriority = true
		case GroupOpenAIFastTierUltrafast:
			allowUltrafast = true
		default:
			return nil, infraerrors.Newf(
				infraerrors.Category(400),
				"INVALID_OPENAI_FAST_ALLOWED_TIERS",
				"invalid openai_fast_allowed_tiers entry: %q",
				entry,
			)
		}
	}
	out := make([]string, 0, 2)
	if allowPriority {
		out = append(out, GroupOpenAIFastTierPriority)
	}
	if allowUltrafast {
		out = append(out, GroupOpenAIFastTierUltrafast)
	}
	return out, nil
}

// NormalizeGroupOpenAIFastDisallowedAction validates the action applied to a
// disallowed accelerated tier. Blank input selects downgrade; supported values
// are block, downgrade, and filter after trimming and lowercasing.
func NormalizeGroupOpenAIFastDisallowedAction(raw string) (string, error) {
	action := strings.ToLower(strings.TrimSpace(raw))
	if action == "" {
		return GroupOpenAIFastDisallowedActionDowngrade, nil
	}
	switch action {
	case GroupOpenAIFastDisallowedActionBlock, GroupOpenAIFastDisallowedActionDowngrade, GroupOpenAIFastDisallowedActionFilter:
		return action, nil
	default:
		return "", infraerrors.Newf(
			infraerrors.Category(400),
			"INVALID_OPENAI_FAST_DISALLOWED_ACTION",
			"invalid openai_fast_disallowed_action: %q",
			raw,
		)
	}
}

// ValidateGroupOpenAIFastCombination rejects contradictory group policies where
// a forced accelerated tier is excluded from allowedTiers. force_priority
// requires priority and force_ultrafast requires ultrafast; follow_request and
// force_off accept any normalized allowedTiers slice.
func ValidateGroupOpenAIFastCombination(policy string, allowedTiers []string) error {
	settings := GroupOpenAIFastSettings{Policy: policy, AllowedTiers: allowedTiers}
	switch policy {
	case GroupOpenAIFastPolicyForcePriority:
		if !settings.AllowsAcceleratedTier(GroupOpenAIFastTierPriority) {
			return infraerrors.Newf(
				infraerrors.Category(400),
				"INVALID_OPENAI_FAST_POLICY",
				"openai_fast_policy=force_priority requires priority in openai_fast_allowed_tiers",
			)
		}
	case GroupOpenAIFastPolicyForceUltrafast:
		if !settings.AllowsAcceleratedTier(GroupOpenAIFastTierUltrafast) {
			return infraerrors.Newf(
				infraerrors.Category(400),
				"INVALID_OPENAI_FAST_POLICY",
				"openai_fast_policy=force_ultrafast requires ultrafast in openai_fast_allowed_tiers",
			)
		}
	}
	return nil
}

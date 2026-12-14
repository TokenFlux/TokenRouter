package tierpolicy

import (
	"fmt"
	"slices"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// decision.go resolves client, group, and API Key service-tier choices for
// OpenAI request execution. Group force_off or a blocking/filtering tier
// restriction stops the decision before key overrides or pricing eligibility
// are read.
//
// Group allowed-tier restrictions check priority and ultrafast tiers (leaving
// standard tiers untouched) and apply block, filter, or downgrade. An eligible
// key may then inject priority or ultrafast, or remove an accelerated request.
// Any newly introduced tier from a key override is checked against group
// restrictions again before being returned, keeping rejection, field removal,
// and tier replacement distinct for HTTP and WebSocket callers.

// These canonical tier constants identify the OpenAI accelerated service tiers
// managed by group and API Key policies.
const (
	OpenAIFastTierPriority  = openai.ServiceTierPriority  // canonical Fast service tier
	OpenAIFastTierUltrafast = openai.ServiceTierUltrafast // canonical Ultra Fast service tier
)

// DecisionInput supplies platform and group acceleration settings along with
// lazy key-policy and pricing callbacks for the shared HTTP and WebSocket decision.
type DecisionInput struct {
	// ServiceTiers comes from the final route. Nil means the catalog has no
	// declaration, while an explicit empty list rules out all acceleration.
	ServiceTiers *[]string
	Model        string // model used for policy diagnostics
	// Group holds the normalized group policy, permitted accelerated tiers, and
	// disallowed-tier action. Zero-valued settings leave all accelerated tiers
	// allowed under follow_request; non-OpenAI callers supply unrestricted
	// defaults so group OpenAI acceleration rules do not affect other platforms.
	Group  routing.GroupOpenAIFastSettings // normalized group acceleration settings
	OpenAI bool                            // provider is an OpenAI target
	// KeyPolicy and CanForceTier are invoked lazily in policy order. Callers
	// supply each callback that the selected branch can reach. Early group
	// decisions can avoid both the key read and its eligibility check.
	KeyPolicy    func() string     // authenticated key policy reader
	CanForceTier func(string) bool // forced tier eligibility check
}

// Decision describes the service tier to write, remove, or reject.
type Decision struct {
	// Tier is a nonempty replacement when selected. An empty tier with neither
	// DeleteField nor Blocked leaves the caller's existing JSON field unchanged.
	Tier        string        // selected normalized tier value
	DeleteField bool          // remove supplied service_tier field
	Blocked     *BlockedError // client-facing policy rejection error
}

// IsAcceleratedTier reports whether the tier is Fast or Ultra Fast.
func IsAcceleratedTier(tier string) bool {
	return tier == OpenAIFastTierPriority || tier == OpenAIFastTierUltrafast
}

// Resolve selects a tier replacement, field removal, or policy rejection from
// the client, group, and key inputs. Callers provide callbacks for reachable
// policy reads; hasField records whether removal has an existing field to target.
//
// Group force_off stops before reading key overrides. Otherwise group
// allowed-tier restrictions block, strip, or downgrade disallowed priority and
// ultrafast tiers according to the group's disallowed action. Key force_on
// retains a group-forced ultrafast tier, and key force_ultrafast can replace a
// passing tier when the target supports it. Any new tier from a key override
// receives a second group restriction check before being returned.
func Resolve(input DecisionInput, rawTier string, hasField bool) Decision {
	normTier := openai.ServiceTierValue(rawTier)
	groupSettings := input.Group
	groupPolicy := groupSettings.Policy
	switch groupPolicy {
	case routing.GroupOpenAIFastPolicyForcePriority:
		normTier, hasField = OpenAIFastTierPriority, true
	case routing.GroupOpenAIFastPolicyForceUltrafast:
		normTier, hasField = OpenAIFastTierUltrafast, true
	}
	supported := func(tier string) bool {
		return !input.OpenAI || input.ServiceTiers == nil || slices.Contains(*input.ServiceTiers, tier)
	}
	allowed := func(tier string) bool { return groupSettings.AllowsAcceleratedTier(tier) && supported(tier) }
	applyGroupRestriction := func(tier string, fieldPresent bool) (Decision, string, bool) {
		if !IsAcceleratedTier(tier) || allowed(tier) {
			return Decision{}, tier, false
		}
		switch groupSettings.EffectiveDisallowedAction() {
		case routing.GroupOpenAIFastDisallowedActionFilter:
			return Decision{DeleteField: fieldPresent}, "", true
		case routing.GroupOpenAIFastDisallowedActionDowngrade:
			if tier == OpenAIFastTierUltrafast && allowed(OpenAIFastTierPriority) {
				return Decision{}, OpenAIFastTierPriority, false
			}
			return Decision{DeleteField: fieldPresent}, "", true
		default:
			message := fmt.Sprintf("openai service_tier=%s is not allowed for this group", tier)
			if groupSettings.AllowsAcceleratedTier(tier) {
				message = fmt.Sprintf("openai service_tier=%s is not supported by model %s", tier, input.Model)
			}
			return Decision{Blocked: &BlockedError{Message: message}}, "", true
		}
	}

	// Stop at the group prohibition before reading key settings; key policy and
	// its pricing eligibility check cannot reopen acceleration for this decision.
	if groupPolicy == routing.GroupOpenAIFastPolicyForceOff {
		if IsAcceleratedTier(normTier) {
			return Decision{DeleteField: hasField}
		}
		return Decision{Tier: normTier}
	}

	// Enforce group allowed-tier limits before reading key overrides. Block and
	// filter finish immediately, while downgrade to priority lets key force_off
	// still disable acceleration without letting key force_ultrafast re-trigger
	// the downgraded ultrafast check.
	decision, adjustedTier, handled := applyGroupRestriction(normTier, hasField)
	if handled {
		return decision
	}
	downgradedFromUltrafast := normTier == OpenAIFastTierUltrafast && adjustedTier == OpenAIFastTierPriority
	normTier = adjustedTier

	candidateTier := normTier
	switch input.KeyPolicy() {
	case apikey.APIKeyFastModePolicyForceOn:
		// Keep the group's higher tier when the key asks for priority, even
		// when this target would otherwise qualify for the key override.
		if (!supported(OpenAIFastTierPriority) || input.CanForceTier(OpenAIFastTierPriority)) && groupPolicy != routing.GroupOpenAIFastPolicyForceUltrafast {
			candidateTier = OpenAIFastTierPriority
		}
	case apikey.APIKeyFastModePolicyForceUltrafast:
		if !downgradedFromUltrafast && (!supported(OpenAIFastTierUltrafast) || input.CanForceTier(OpenAIFastTierUltrafast)) {
			candidateTier = OpenAIFastTierUltrafast
		}
	case apikey.APIKeyFastModePolicyForceOff:
		// Remove OpenAI accelerated tiers without disturbing standard labels or
		// another provider's tier handling.
		if input.OpenAI && IsAcceleratedTier(normTier) {
			return Decision{DeleteField: hasField}
		}
	}

	// Evaluate a newly introduced tier against group restrictions so forcing it
	// through a key cannot bypass the group's allowed-tier policy.
	if candidateTier != normTier {
		decision, adjustedTier, handled := applyGroupRestriction(candidateTier, hasField)
		if handled {
			return decision
		}
		candidateTier = adjustedTier
	}
	return Decision{Tier: candidateTier}
}

// ApplyBody applies the resolved Fast policy to the service_tier JSON field
// and writes canonical labels such as priority for fast. Empty bodies bypass
// all callbacks; blocking or JSON mutation errors return the supplied body
// with an error.
func ApplyBody(body []byte, input DecisionInput) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	tierResult := gjson.GetBytes(body, "service_tier")
	decision := Resolve(input, tierResult.String(), tierResult.Exists())
	if decision.Blocked != nil {
		return body, decision.Blocked
	}
	if decision.DeleteField {
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		if err != nil {
			return body, fmt.Errorf("strip service_tier from body: %w", err)
		}
		return trimmed, nil
	}
	if decision.Tier != "" && (!tierResult.Exists() || decision.Tier != tierResult.String()) {
		updated, err := sjson.SetBytes(body, "service_tier", decision.Tier)
		if err != nil {
			return body, fmt.Errorf("apply service_tier to body: %w", err)
		}
		return updated, nil
	}
	return body, nil
}

package tierpolicy

import (
	"fmt"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// decision.go resolves client, group, system, and API Key service-tier choices
// for request execution. A system action on the initial tier ends the decision
// before group restrictions, key policy, or pricing eligibility are read, and a
// group force_off or blocking/filtering restriction also stops a later key
// override.
//
// When the system passes the initial tier, group allowed-tier restrictions
// check priority and ultrafast tiers (leaving flex and standard tiers
// untouched) and apply block, filter, or downgrade. An eligible key may then
// inject priority or ultrafast, or remove an accelerated request. Any newly
// introduced tier from a key override is checked against system rules and group
// restrictions again before being returned, keeping rejection, field removal,
// and tier replacement distinct for HTTP and WebSocket callers.

// DecisionInput supplies platform and group acceleration settings along with
// lazy rule and pricing callbacks for the shared HTTP and WebSocket decision.
type DecisionInput struct {
	Model string // model used for policy diagnostics
	// Group holds the normalized group policy, permitted accelerated tiers, and
	// disallowed-tier action. Zero-valued settings leave all accelerated tiers
	// allowed under follow_request; non-OpenAI callers supply unrestricted
	// defaults so group OpenAI acceleration rules do not affect other platforms.
	Group  routing.GroupOpenAIFastSettings // normalized group acceleration settings
	OpenAI bool                            // provider is an OpenAI target
	// Evaluate, KeyPolicy, and CanForceTier are invoked lazily in policy order.
	// Callers supply each callback that the selected branch can reach. Early system
	// and group decisions can avoid both the key read and its eligibility check.
	Evaluate     func(string) (string, string) // system action and message reader
	KeyPolicy    func() string                 // authenticated key policy reader
	CanForceTier func(string) bool             // forced tier eligibility check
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
// the client, group, system, and key inputs. Callers provide callbacks for
// reachable policy reads; hasField records whether removal has an existing
// field to target.
//
// Group forcing precedes the first system check. A handled system action ends
// resolution, while a passing action permits group force_off, group
// allowed-tier restrictions, and key policy to run. Disallowed accelerated tiers
// are blocked, stripped, or downgraded to priority (rechecking system rules
// when downgraded) according to the group's disallowed action. Key force_on
// retains a group-forced ultrafast tier, and key force_ultrafast can replace a
// passing tier when the target supports it. Any new tier from a key override
// receives a second system check and group restriction check before being
// returned.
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
	applySystemAction := func(tier string) (Decision, bool) {
		action, errMsg := input.Evaluate(tier)
		switch action {
		case "block":
			if errMsg == "" {
				errMsg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", tier, input.Model)
			}
			return Decision{Blocked: &BlockedError{Message: errMsg}}, true
		case "filter":
			return Decision{DeleteField: true}, true
		case OpenAIFastPolicyActionForcePriority:
			return Decision{Tier: OpenAIFastTierPriority}, true
		case OpenAIFastPolicyActionForceUltrafast:
			return Decision{Tier: OpenAIFastTierUltrafast}, true
		default:
			return Decision{}, false
		}
	}
	applyGroupRestriction := func(tier string, fieldPresent, recheckSystem bool) (Decision, string, bool) {
		if !IsAcceleratedTier(tier) || groupSettings.AllowsAcceleratedTier(tier) {
			return Decision{}, tier, false
		}
		switch groupSettings.EffectiveDisallowedAction() {
		case routing.GroupOpenAIFastDisallowedActionFilter:
			return Decision{DeleteField: fieldPresent}, "", true
		case routing.GroupOpenAIFastDisallowedActionDowngrade:
			if tier == OpenAIFastTierUltrafast && groupSettings.AllowsAcceleratedTier(OpenAIFastTierPriority) {
				// Re-evaluate system rules when downgrading to priority so global
				// priority rules keep final precedence over the group rewrite.
				if recheckSystem {
					if decision, handled := applySystemAction(OpenAIFastTierPriority); handled {
						return decision, "", true
					}
				}
				return Decision{}, OpenAIFastTierPriority, false
			}
			return Decision{DeleteField: fieldPresent}, "", true
		default:
			return Decision{
				Blocked: &BlockedError{
					Message: fmt.Sprintf("openai service_tier=%s is not allowed for this group", tier),
				},
			}, "", true
		}
	}

	// Return a handled system action before reading key settings, so its block or
	// filter determines this request even when the key would enable acceleration.
	if normTier != "" {
		if decision, handled := applySystemAction(normTier); handled {
			return decision
		}
	}

	// Stop at the group prohibition after system evaluation; key policy and its
	// pricing eligibility read cannot reopen acceleration for this decision.
	if groupPolicy == routing.GroupOpenAIFastPolicyForceOff {
		if IsAcceleratedTier(normTier) {
			return Decision{DeleteField: hasField}
		}
		return Decision{Tier: normTier}
	}

	// Enforce group allowed-tier limits after system rules pass. Block and filter
	// finish before reading key overrides, while downgrade to priority lets key
	// force_off still disable acceleration without letting key force_ultrafast
	// re-trigger the downgraded ultrafast check.
	decision, adjustedTier, handled := applyGroupRestriction(normTier, hasField, true)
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
		if input.CanForceTier(OpenAIFastTierPriority) && groupPolicy != routing.GroupOpenAIFastPolicyForceUltrafast {
			candidateTier = OpenAIFastTierPriority
		}
	case apikey.APIKeyFastModePolicyForceUltrafast:
		if !downgradedFromUltrafast && input.CanForceTier(OpenAIFastTierUltrafast) {
			candidateTier = OpenAIFastTierUltrafast
		}
	case apikey.APIKeyFastModePolicyForceOff:
		// Remove OpenAI accelerated tiers without disturbing other recognized
		// tiers such as flex and scale or another provider's tier handling.
		if input.OpenAI && IsAcceleratedTier(normTier) {
			return Decision{DeleteField: hasField}
		}
	}

	// Evaluate a newly introduced tier against system rules and group
	// restrictions, so forcing it through a key cannot bypass either layer.
	if candidateTier != normTier {
		if decision, handled := applySystemAction(candidateTier); handled {
			return decision
		}
		recheckSystem := normTier != OpenAIFastTierPriority
		decision, adjustedTier, handled := applyGroupRestriction(candidateTier, hasField, recheckSystem)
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

package routing

import (
	"fmt"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// reasoning.go normalizes group reasoning controls and selects model-scoped
// effort mappings.
// Group reasoning policy maps a client's supplied effort before comparing its
// ranked ceiling. All providers use the same fixed levels. None is a
// mapping choice outside the ceiling ordering.
//
// Model-scoped mappings choose exact matches first, then the longer matching
// prefix or suffix, and finally unscoped rules. Saved order breaks ties within
// the same strength and pattern length so overlapping rules produce a
// deterministic choice. Administrative normalization rejects duplicate
// source-and-scope keys and bounds configuration size; request mapping keeps
// unknown or unmatched supplied values trimmed so the downstream execution
// resolver can interpret them.

// Reasoning configuration limits bound accepted mapping payloads; action labels
// choose over-limit handling, and match labels define supported model-scope
// comparisons.
const (
	// Mapping limits bound saved entry counts and normalized string bytes before
	// the administrator's ordered rewrite rules can reach request policy.
	MaxReasoningEffortMappings = 64  // maximum mapping entry count
	MaxReasoningEffortModelLen = 200 // maximum scoped model bytes

	// ReasoningEffortOverLimitDowngrade and ReasoningEffortOverLimitDeny select
	// whether the group ceiling clamps or rejects excessive ranked requests.
	ReasoningEffortOverLimitDowngrade = "downgrade" // clamp to group ceiling
	ReasoningEffortOverLimitDeny      = "deny"      // reject above group ceiling

	// ReasoningEffortMatchExact, ReasoningEffortMatchPrefix, and
	// ReasoningEffortMatchSuffix name the supported comparisons used to scope
	// effort rules to request model identities.
	ReasoningEffortMatchExact  = "exact"  // equal full request identity
	ReasoningEffortMatchPrefix = "prefix" // matching request name prefix
	ReasoningEffortMatchSuffix = "suffix" // matching request name suffix
)

// ReasoningEffortPolicy applies the group's model-scoped rewrite followed by
// its ceiling. Missing effort always leaves the provider's ordinary path intact.
type ReasoningEffortPolicy struct {
	Mappings  []ReasoningEffortMapping // ordered, one-hop effort rules
	Max       string                   // highest permitted ranked choice
	OverLimit string                   // downgrade or deny
}

// ReasoningEffortOverLimitError reports the requested effort and group ceiling
// under rejection policy.
type ReasoningEffortOverLimitError struct {
	// Requested and Max describe the ranked effort comparison that caused a deny
	// decision. Error uses whichever labels are present to produce the public
	// rejection detail.
	Requested string // requested ranked effort label
	Max       string // group ranked effort ceiling
}

// ReasoningEffortMapping aliases the group's request-effort rewrite and
// model-scope configuration.
type ReasoningEffortMapping = accessview.ReasoningEffortMapping

// Error formats an over-limit rejection using trimmed request and ceiling
// labels. A nil receiver or absent labels uses the generic message; a single
// populated label contributes its corresponding detail.
func (e *ReasoningEffortOverLimitError) Error() string {
	if e == nil {
		return "reasoning effort exceeds this group's limit"
	}
	requested := strings.TrimSpace(e.Requested)
	max := strings.TrimSpace(e.Max)
	if requested == "" && max == "" {
		return "reasoning effort exceeds this group's limit"
	}
	if requested == "" {
		return fmt.Sprintf("reasoning effort exceeds this group's limit of %q", max)
	}
	if max == "" {
		return fmt.Sprintf("reasoning effort %q exceeds this group's limit", requested)
	}
	return fmt.Sprintf("reasoning effort %q exceeds this group's limit of %q", requested, max)
}

// NormalizeMaxReasoningEffort trims, lowercases, and removes separators from
// recognized ranked effort labels. Unknown, empty, and noncomparable none
// values return empty, representing no group ceiling when used as configuration.
func NormalizeMaxReasoningEffort(raw string) string {
	value := protocol.NormalizeReasoningEffort(raw)
	if value == protocol.ReasoningNone {
		return ""
	}
	return value
}

// ParseMaxReasoningEffort accepts a blank ceiling or a ranked group level.
func ParseMaxReasoningEffort(raw string) (string, error) {
	value := NormalizeMaxReasoningEffort(raw)
	if value == "" && strings.TrimSpace(raw) != "" {
		return "", fmt.Errorf("reasoning effort ceiling %q is not supported", raw)
	}
	return value, nil
}

// NormalizeMaxReasoningEffortOverLimit trims and lowercases the configured
// action, defaulting blank input to downgrade. Deny remains distinct, and
// unknown actions return empty so callers can reject invalid settings.
func NormalizeMaxReasoningEffortOverLimit(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ReasoningEffortOverLimitDowngrade:
		return ReasoningEffortOverLimitDowngrade
	case ReasoningEffortOverLimitDeny:
		return ReasoningEffortOverLimitDeny
	default:
		return ""
	}
}

// ParseReasoningEffortOverLimit rejects unknown actions on group writes.
func ParseReasoningEffortOverLimit(raw string) (string, error) {
	value := NormalizeMaxReasoningEffortOverLimit(raw)
	if value == "" {
		return "", fmt.Errorf("reasoning effort over-limit action %q is not supported", raw)
	}
	return value, nil
}

// ReasoningEffortRank returns ascending ranks from minimal through max after
// label normalization. Unknown labels and none return zero with false, keeping
// them outside group effort comparisons.
func ReasoningEffortRank(raw string) (int, bool) {
	switch NormalizeMaxReasoningEffort(raw) {
	case "minimal":
		return 1, true
	case "low":
		return 2, true
	case "medium":
		return 3, true
	case "high":
		return 4, true
	case "xhigh":
		return 5, true
	case "max":
		return 6, true
	default:
		return 0, false
	}
}

// NormalizeReasoningEffortMatchType normalizes exact, prefix, or suffix scopes
// and defaults a populated model to exact. An empty model returns an empty
// global scope even when matchType contains other text.
func NormalizeReasoningEffortMatchType(matchType, model string) (string, error) {
	model = strings.TrimSpace(model)
	matchType = strings.ToLower(strings.TrimSpace(matchType))
	if model == "" {
		return "", nil
	}
	switch matchType {
	case "", ReasoningEffortMatchExact:
		return ReasoningEffortMatchExact, nil
	case ReasoningEffortMatchPrefix:
		return ReasoningEffortMatchPrefix, nil
	case ReasoningEffortMatchSuffix:
		return ReasoningEffortMatchSuffix, nil
	default:
		return "", fmt.Errorf("invalid match_type %q", matchType)
	}
}

// ReasoningEffortMappingDuplicateKey joins source effort, match type, and
// normalized model with NUL separators. Callers normalize the first two values
// before using this case-insensitive model key to reject duplicate scopes.
func ReasoningEffortMappingDuplicateKey(from, matchType, model string) string {
	return from + "\x00" + matchType + "\x00" + strings.ToLower(strings.TrimSpace(model))
}

// RequestModelMatchesReasoningEffortMapping compares trimmed lowercase model
// text under the supplied normalized match type. Empty match type accepts every
// request; populated scopes need nonempty names, and unknown match types
// reject.
func RequestModelMatchesReasoningEffortMapping(requestModel, matchType, mappingModel string) bool {
	scope := strings.ToLower(strings.TrimSpace(mappingModel))
	req := strings.ToLower(strings.TrimSpace(requestModel))
	switch matchType {
	case "":
		return true
	case ReasoningEffortMatchExact:
		return scope != "" && scope == req
	case ReasoningEffortMatchPrefix:
		return scope != "" && req != "" && strings.HasPrefix(req, scope)
	case ReasoningEffortMatchSuffix:
		return scope != "" && req != "" && strings.HasSuffix(req, scope)
	default:
		return false
	}
}

// SelectReasoningEffortMapping chooses a matching rewrite for a normalized
// source effort and request model. Invalid match-type rules are skipped, and
// matching rules compete by scope strength before specificity.
//
// Exact rules beat prefix or suffix rules, which beat global rules. Longer
// scoped patterns win within the same strength, and earlier configured indices
// break remaining ties, keeping overlap decisions independent of incidental
// candidate traversal. With no matching candidate, the result is a zero
// mapping with false; a selected value retains its configured target text.
func SelectReasoningEffortMapping(mappings []ReasoningEffortMapping, from, requestModel string) (ReasoningEffortMapping, bool) {
	// candidate records a matched rewrite and its deterministic precedence inputs.
	type candidate struct {
		mapping       ReasoningEffortMapping // matched configured rewrite value
		matchStrength int                    // exact scoped or global precedence
		patternLen    int                    // case-folded model pattern bytes
		index         int                    // original configured rule position
	}
	candidates := make([]candidate, 0, len(mappings))
	for i, mapping := range mappings {
		if protocol.NormalizeReasoningEffort(mapping.From) != from {
			continue
		}
		model := strings.TrimSpace(mapping.Model)
		matchType, err := NormalizeReasoningEffortMatchType(mapping.MatchType, model)
		if err != nil {
			// Runtime inputs can include unvalidated saved rules. Skip an invalid match
			// type so it cannot override another usable configured effort mapping.
			continue
		}
		if !RequestModelMatchesReasoningEffortMapping(requestModel, matchType, model) {
			continue
		}
		strength := 1
		patternLen := 0
		switch matchType {
		case ReasoningEffortMatchExact:
			strength = 3
		case ReasoningEffortMatchPrefix, ReasoningEffortMatchSuffix:
			strength = 2
			patternLen = len(strings.ToLower(model))
		}
		candidates = append(candidates, candidate{
			mapping:       mapping,
			matchStrength: strength,
			patternLen:    patternLen,
			index:         i,
		})
	}
	if len(candidates) == 0 {
		return ReasoningEffortMapping{}, false
	}
	best := candidates[0]
	for _, item := range candidates[1:] {
		if item.matchStrength != best.matchStrength {
			if item.matchStrength > best.matchStrength {
				best = item
			}
			continue
		}
		if item.patternLen != best.patternLen {
			if item.patternLen > best.patternLen {
				best = item
			}
			continue
		}
		if item.index < best.index {
			best = item
		}
	}
	return best.mapping, true
}

// NormalizeReasoningEffortMappings validates and returns a new ordered slice of
// canonical rewrite rules. It limits entry count, normalizes source and target
// group effort, and trims model scope text before checking its byte
// length.
//
// A populated model defaults to exact matching; an empty model discards its
// match type and becomes global. Duplicate keys combine normalized source,
// scope type, and case-folded model, so the same source can remain in distinct
// scopes. The first invalid rule rejects the entire result, and an empty input
// returns an allocated empty slice.
func NormalizeReasoningEffortMappings(raw []ReasoningEffortMapping) ([]ReasoningEffortMapping, error) {
	// Bound administrator rule count before allocating the normalized mapping
	// slice.
	if len(raw) > MaxReasoningEffortMappings {
		return nil, fmt.Errorf("reasoning effort mappings cannot exceed %d entries", MaxReasoningEffortMappings)
	}

	normalized := make([]ReasoningEffortMapping, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, mapping := range raw {
		from := protocol.NormalizeReasoningEffort(mapping.From)
		to := protocol.NormalizeReasoningEffort(mapping.To)
		if from == "" || to == "" {
			return nil, fmt.Errorf("reasoning effort mapping %d contains an empty or unknown value", i+1)
		}
		model := strings.TrimSpace(mapping.Model)
		// Scoped model limits count UTF-8 bytes after trimming.
		if len(model) > MaxReasoningEffortModelLen {
			return nil, fmt.Errorf("reasoning effort mapping %d model cannot exceed %d characters", i+1, MaxReasoningEffortModelLen)
		}
		matchType, err := NormalizeReasoningEffortMatchType(mapping.MatchType, model)
		if err != nil {
			return nil, fmt.Errorf("reasoning effort mapping %d: %w", i+1, err)
		}
		key := ReasoningEffortMappingDuplicateKey(from, matchType, model)
		if _, exists := seen[key]; exists {
			if model == "" {
				return nil, fmt.Errorf("duplicate reasoning effort mapping source %q", from)
			}
			return nil, fmt.Errorf("duplicate reasoning effort mapping source %q for %s model %q", from, matchType, strings.ToLower(model))
		}
		seen[key] = struct{}{}
		normalized = append(normalized, ReasoningEffortMapping{
			From:      from,
			To:        to,
			MatchType: matchType,
			Model:     model,
		})
	}
	return normalized, nil
}

// EffortPolicy detaches the current group policy for directory and request use.
func (g *Group) EffortPolicy() ReasoningEffortPolicy {
	if g == nil {
		return ReasoningEffortPolicy{}
	}
	return ReasoningEffortPolicy{Mappings: slices.Clone(g.ReasoningEffortMappings), Max: g.MaxReasoningEffort, OverLimit: g.MaxReasoningEffortOverLimit}
}

// Resolve returns the effective effort before provider selection. A rejected
// request has no selectable route, even when another effort would be accepted.
func (p ReasoningEffortPolicy) Resolve(model, requested string) (string, error) {
	if requested == "" {
		return "", nil
	}
	effective, _ := MapReasoningEffort(requested, p.Mappings, model)
	rank, ranked := ReasoningEffortRank(effective)
	if !ranked {
		return effective, nil
	}
	effective = NormalizeMaxReasoningEffort(effective)
	if ceiling, limited := ReasoningEffortRank(p.Max); limited && rank > ceiling {
		maxEffort := NormalizeMaxReasoningEffort(p.Max)
		if NormalizeMaxReasoningEffortOverLimit(p.OverLimit) == ReasoningEffortOverLimitDeny {
			return "", &ReasoningEffortOverLimitError{Requested: effective, Max: maxEffort}
		}
		return maxEffort, nil
	}
	return effective, nil
}

// MapReasoningEffort applies one selected rewrite to a recognized client effort
// and request model. Unknown or unmatched inputs return their trimmed supplied
// text with false; matched targets are trimmed without another rewrite.
func MapReasoningEffort(raw string, mappings []ReasoningEffortMapping, requestModel string) (string, bool) {
	value := strings.TrimSpace(raw)
	canonical := protocol.NormalizeReasoningEffort(value)
	if canonical == "" {
		return value, false
	}
	mapping, ok := SelectReasoningEffortMapping(mappings, canonical, requestModel)
	if !ok {
		return value, false
	}
	return strings.TrimSpace(mapping.To), true
}

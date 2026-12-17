package routing

import (
	"strings"
)

// group_models_list.go normalizes ordered custom model lists and filters
// administrator and gateway catalogues against the same candidates.
// Custom model lists preserve the administrator's selected order and
// distinguish a disabled list from a configured list with usable names.
// Normalization trims blank entries and removes exact duplicates before catalog
// and probe selectors consume the values.

// NormalizeGroupModelsListConfig returns a trimmed list with the first
// occurrence of each case-sensitive model ID. Enabled is retained independently
// of the entries; an empty or wholly blank list has nil Models, and the output
// slice has separate storage when the result contains entries.
func NormalizeGroupModelsListConfig(cfg GroupModelsListConfig) GroupModelsListConfig {
	out := GroupModelsListConfig{Enabled: cfg.Enabled}
	if len(cfg.Models) == 0 {
		return out
	}

	seen := make(map[string]struct{}, len(cfg.Models))
	out.Models = make([]string, 0, len(cfg.Models))
	for _, model := range cfg.Models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		out.Models = append(out.Models, model)
	}
	if len(out.Models) == 0 {
		out.Models = nil
	}
	return out
}

// CustomModelsListEnabled reports whether the group enables a list with at
// least one stored entry. Nil groups, disabled lists, and empty lists return
// false; callers normalize model text separately before relying on the entries.
func (g *Group) CustomModelsListEnabled() bool {
	return g != nil && g.ModelsListConfig.Enabled && len(g.ModelsListConfig.Models) > 0
}

// FilterModelsListCandidates returns selected model IDs admitted by exact or
// trailing-wildcard candidate patterns, in the administrator's selected order.
// It trims and deduplicates selected names before checking them, while candidate
// patterns are trimmed for comparison.
//
// An empty candidate slice or a selection with no usable names returns nil.
// Populated inputs with no matching names return an allocated empty slice,
// allowing GroupAdmin's candidate response to retain an empty intersection.
// The returned collection has its own storage.
func FilterModelsListCandidates(candidates []string, selectedModels []string) []string {
	normalizedSelected := NormalizeGroupModelsListConfig(GroupModelsListConfig{
		Enabled: true,
		Models:  selectedModels,
	}).Models
	if len(normalizedSelected) == 0 {
		return nil
	}

	if len(candidates) == 0 {
		return nil
	}

	allowed := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" {
			allowed = append(allowed, candidate)
		}
	}

	// Iterate selected names when intersecting with requestable patterns so the
	// model picker retains administrator order even after candidate enumeration is
	// sorted.
	filtered := make([]string, 0, len(normalizedSelected))
	for _, model := range normalizedSelected {
		if ModelsListCandidateAllowsModel(allowed, model) {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

// ModelsListCandidateAllowsModel reports whether an exact or trailing-wildcard
// candidate admits the selected ID. Matching is case-sensitive and inputs are
// used as supplied; a bare asterisk accepts every model.
func ModelsListCandidateAllowsModel(availablePatterns []string, model string) bool {
	for _, pattern := range availablePatterns {
		if pattern == model {
			return true
		}
		if strings.HasSuffix(pattern, "*") && strings.HasPrefix(model, strings.TrimSuffix(pattern, "*")) {
			return true
		}
	}
	return false
}

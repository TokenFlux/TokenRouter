package modelmap

import "strings"

// action.go preserves trailing-star semantics for allowlists, filters and provider selection.
// These conditions do not map one model identity to another.

// MatchesAny reports whether any configured exact or trailing-wildcard pattern
// matches model. Empty lists match nothing; the literal star pattern matches
// every string through the shared pattern matcher.
func MatchesAny(model string, whitelist []string) bool {
	for _, pattern := range whitelist {
		if Matches(pattern, model) {
			return true
		}
	}
	return false
}

// ResolveValue selects an exact key or the longest matching trailing-star
// pattern accepted by accept (or any entry when accept is nil). Empty requests
// and empty maps return the zero value and false. Lexical pattern order breaks
// equal-length ties without allocating or depending on map traversal order.
func ResolveValue[V any](mapping map[string]V, requestedModel string, accept func(V) bool) (V, bool) {
	var zero V
	if requestedModel == "" || len(mapping) == 0 {
		return zero, false
	}
	if value, ok := mapping[requestedModel]; ok && (accept == nil || accept(value)) {
		return value, true
	}
	return matchWildcardValue(mapping, requestedModel, accept)
}

func matchWildcardValue[V any](mapping map[string]V, requestedModel string, accept func(V) bool) (V, bool) {
	var (
		bestPattern string
		bestValue   V
		found       bool
	)
	for pattern, value := range mapping {
		if !Matches(pattern, requestedModel) || (accept != nil && !accept(value)) {
			continue
		}
		if !found || len(pattern) > len(bestPattern) || (len(pattern) == len(bestPattern) && pattern < bestPattern) {
			bestPattern, bestValue, found = pattern, value, true
		}
	}
	return bestValue, found
}

// Matches reports whether str equals a literal pattern or has its trailing-star
// prefix. Matching is case-sensitive, internal stars stay literal, and a star
// alone accepts any string.
func Matches(pattern, str string) bool {
	if strings.HasSuffix(pattern, "*") {
		prefix := pattern[:len(pattern)-1]
		return strings.HasPrefix(str, prefix)
	}
	return pattern == str
}

// MatchesFold reports whether str equals pattern under Unicode case folding or
// shares its case-insensitive trailing-star prefix.
func MatchesFold(pattern, str string) bool {
	if strings.EqualFold(str, pattern) {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		prefix := strings.ToLower(pattern[:len(pattern)-1])
		return strings.HasPrefix(strings.ToLower(str), prefix)
	}
	return false
}

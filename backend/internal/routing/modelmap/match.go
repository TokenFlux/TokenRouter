package modelmap

import (
	"maps"
	"sort"
	"strings"
)

// match.go resolves one-step model mappings and trailing-star wildcard patterns
// with deterministic precedence.
// Model rewrites apply one selected mapping so an alias does not recursively
// follow its target through the same table. Exact keys always precede wildcard
// prefixes, and overlapping wildcards choose the longest matching byte length
// with lexical order breaking ties.
//
// Wildcard matching recognizes a final star as a prefix rule and treats other
// text literally. Single-pass best-match scans (and pre-sorted Compiled tables
// for repeated queries) make selection independent of Go map traversal,
// allowing the same saved rules to choose the same upstream name on every
// request. Unmatched input remains available with a false match flag for
// callers that retain the requested model.

// Compiled indexes one case-sensitive source-to-target mapping for repeated
// exact-first, longest-wildcard lookups.
type Compiled struct {
	exact    map[string]string // caller-supplied one-hop mapping targets
	patterns []string          // terminal wildcard sources sorted by specificity
}

// Compile indexes mapping for repeated lookups. The caller keeps mapping
// immutable for the lifetime of the returned Compiled table.
func Compile(mapping map[string]string) Compiled {
	compiled := Compiled{exact: mapping}
	for pattern := range mapping {
		if strings.HasSuffix(pattern, "*") {
			compiled.patterns = append(compiled.patterns, pattern)
		}
	}
	sort.Slice(compiled.patterns, func(i, j int) bool {
		left, right := compiled.patterns[i], compiled.patterns[j]
		if len(left) != len(right) {
			return len(left) > len(right)
		}
		return left < right
	})
	return compiled
}

// Mapping returns a shallow copy of the underlying mapping table.
func (c Compiled) Mapping() map[string]string {
	return maps.Clone(c.exact)
}

// Resolve applies one case-sensitive mapping lookup, preferring an exact key
// before the longest matching trailing-star wildcard.
func (c Compiled) Resolve(requestedModel string) (string, bool) {
	if requestedModel == "" || len(c.exact) == 0 {
		return requestedModel, false
	}
	if mapped, ok := c.exact[requestedModel]; ok {
		return mapped, true
	}
	return c.matchWildcard(requestedModel)
}

// ResolveTrimmedFallback applies one case-sensitive lookup that checks exact
// keys (raw, then trimmed) before matching trailing-star wildcards (trimmed,
// then raw). That prevents an untrimmed wildcard such as " *" from shadowing a
// trimmed exact key.
func (c Compiled) ResolveTrimmedFallback(requestedModel string) (string, bool) {
	if requestedModel == "" || len(c.exact) == 0 {
		return requestedModel, false
	}
	if mapped, ok := c.exact[requestedModel]; ok {
		return mapped, true
	}
	trimmed := strings.TrimSpace(requestedModel)
	if trimmed != "" && trimmed != requestedModel {
		if mapped, ok := c.exact[trimmed]; ok {
			return mapped, true
		}
		if mapped, ok := c.matchWildcard(trimmed); ok {
			return mapped, true
		}
	}
	if mapped, ok := c.matchWildcard(requestedModel); ok {
		return mapped, true
	}
	return requestedModel, false
}

// matchWildcard returns the target of the first matching sorted wildcard.
func (c Compiled) matchWildcard(requestedModel string) (string, bool) {
	for _, pattern := range c.patterns {
		if Matches(pattern, requestedModel) {
			return c.exact[pattern], true
		}
	}
	return requestedModel, false
}

// Resolve applies one model mapping, preferring a literal key before matching
// patterns. Empty requests return empty and false; unmatched nonempty requests
// retain their supplied name, and targets are not mapped again.
func Resolve(mapping map[string]string, requestedModel string) (mappedModel string, matched bool) {
	if requestedModel == "" {
		return "", false
	}
	if mapped, ok := ResolveValue(mapping, requestedModel, nil); ok {
		return mapped, true
	}
	return requestedModel, false
}

// ResolveTrimmedFallback resolves requestedModel with exact keys (raw, then
// trimmed) checked before trailing-star wildcards (trimmed, then raw),
// matching Compiled.ResolveTrimmedFallback.
func ResolveTrimmedFallback(mapping map[string]string, requestedModel string) (string, bool) {
	if requestedModel == "" || len(mapping) == 0 {
		return requestedModel, false
	}
	if mapped, ok := mapping[requestedModel]; ok {
		return mapped, true
	}
	trimmed := strings.TrimSpace(requestedModel)
	if trimmed != "" && trimmed != requestedModel {
		if mapped, ok := mapping[trimmed]; ok {
			return mapped, true
		}
		if mapped, ok := matchWildcardValue(mapping, trimmed, nil); ok {
			return mapped, true
		}
	}
	if mapped, ok := matchWildcardValue(mapping, requestedModel, nil); ok {
		return mapped, true
	}
	return requestedModel, false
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

// ResolveFold selects a case-insensitive exact key before the longest matching
// trailing-star prefix in a single pass. Among equal-length matches (or exact
// keys differing only in case), lowercase spelling and then original spelling
// break ties deterministically.
func ResolveFold(mapping map[string]string, requestedModel string) (string, bool) {
	if requestedModel == "" || len(mapping) == 0 {
		return requestedModel, false
	}
	lowerModel := strings.ToLower(requestedModel)
	var (
		hasExact   bool
		exactKey   string
		exactLower string
		exactVal   string

		hasWild   bool
		wildKey   string
		wildLower string
		wildVal   string
	)
	for pattern, target := range mapping {
		if strings.EqualFold(pattern, requestedModel) {
			lower := strings.ToLower(pattern)
			if !hasExact || lower < exactLower || (lower == exactLower && pattern < exactKey) {
				hasExact, exactKey, exactLower, exactVal = true, pattern, lower, target
			}
			continue
		}
		if !strings.HasSuffix(pattern, "*") {
			continue
		}
		lower := strings.ToLower(pattern)
		if !strings.HasPrefix(lowerModel, lower[:len(lower)-1]) {
			continue
		}
		if !hasWild || len(lower) > len(wildLower) || (len(lower) == len(wildLower) && (lower < wildLower || (lower == wildLower && pattern < wildKey))) {
			hasWild, wildKey, wildLower, wildVal = true, pattern, lower, target
		}
	}
	if hasExact {
		return exactVal, true
	}
	if hasWild {
		return wildVal, true
	}
	return requestedModel, false
}

// MatchWildcard chooses the longest matching pattern and returns its configured
// target with true. Exact strings are also eligible because Matches handles
// them alongside trailing-star prefixes.
//
// Matching is performed in a single pass choosing longest byte length and then
// lexical order, removing map-iteration dependence without sorting. When no
// pattern matches, the request name is returned unchanged with false.
func MatchWildcard(mapping map[string]string, requestedModel string) (string, bool) {
	if mapped, ok := matchWildcardValue(mapping, requestedModel, nil); ok {
		return mapped, true
	}
	return requestedModel, false
}

// matchWildcardValue returns the value for the longest matching pattern
// satisfying accept, breaking equal-length ties lexically.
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

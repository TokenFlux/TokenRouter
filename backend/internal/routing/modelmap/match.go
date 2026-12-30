package modelmap

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// match.go ranks one-hop model ID rewrites and references. Direct resolution
// and immutable indexes share the same pattern identity and conflict rules.
// Policy filters that do not rewrite IDs retain their separate matching syntax.

// ErrConflict identifies incompatible targets at the winning priority.
var ErrConflict = errors.New("ambiguous model mapping")

// Pattern compares a folded model with a literal or a single-star source.
// @project-doc docs/domains/routing_and_billing.md#model_id_patterns
type Pattern struct {
	prefix, suffix string
	fixed, leading int
	wildcard       bool
}

// Result preserves the distinction between a miss, an identity mapping and
// an ambiguous winning source. A conflict has no usable destination.
type Result struct {
	Target   string
	Matched  bool
	Conflict bool
}

// Compiled keeps exact lookup constant-time and wildcards in priority order.
// The original map must stay immutable for the lifetime of the index.
type Compiled struct {
	mapping  map[string]string
	exact    map[string]Result
	patterns []indexedPattern
}

type indexedPattern struct {
	pattern Pattern
	result  Result
}

// Normalize folds the comparison key without changing the saved spelling.
func Normalize(source string) string {
	return strings.ToLower(strings.TrimSpace(source))
}

// Parse rejects empty sources and repeated stars. All other characters are literal.
func Parse(source string) (Pattern, bool) {
	name := Normalize(source)
	prefix, suffix, wild := strings.Cut(name, "*")
	if name == "" || strings.Contains(suffix, "*") {
		return Pattern{}, false
	}
	leading := utf8.RuneCountInString(prefix)
	return Pattern{prefix: prefix, suffix: suffix, wildcard: wild, leading: leading, fixed: leading + utf8.RuneCountInString(suffix)}, true
}

// Concrete reports whether a target names one model.
func Concrete(target string) bool {
	return strings.TrimSpace(target) != "" && !strings.Contains(target, "*")
}

// Wildcard distinguishes patterns from exact keys for indexed lookup.
func (p Pattern) Wildcard() bool { return p.wildcard }

// Matches expects a normalized, complete model ID. The two ends cannot
// consume the same characters even when the star consumes an empty string.
func (p Pattern) Matches(name string) bool {
	if !p.wildcard {
		return name != "" && name == p.prefix
	}
	return name != "" && len(name) >= len(p.prefix)+len(p.suffix) && strings.HasPrefix(name, p.prefix) && strings.HasSuffix(name, p.suffix)
}

// Compare returns a positive value when p is more specific than other.
// Matching patterns of equal rank necessarily have the same normalized source.
func (p Pattern) Compare(other Pattern) int {
	if p.wildcard != other.wildcard {
		if p.wildcard {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(p.fixed, other.fixed), cmp.Compare(p.leading, other.leading))
}

// merge retains conflicts even if a third duplicate repeats a previous target.
func (r Result) merge(target string) Result {
	target = strings.TrimSpace(target)
	if r.Conflict || strings.Contains(target, "*") || (r.Matched && r.Target != target) {
		return Result{Conflict: true}
	}
	return Result{Target: target, Matched: true}
}

// Lookup scans one table without sorting or materializing a second map.
// A narrower match supersedes any ambiguity among lower-ranked sources.
func Lookup(mapping map[string]string, requested string) Result {
	name := Normalize(requested)
	result := Result{Target: requested}
	if name == "" {
		return result
	}
	var best Pattern
	for source, target := range mapping {
		pattern, ok := Parse(source)
		if !ok || !pattern.Matches(name) {
			continue
		}
		if result.Matched || result.Conflict {
			order := pattern.Compare(best)
			if order < 0 {
				continue
			}
			if order > 0 {
				result = Result{}
			}
		}
		best = pattern
		result = result.merge(target)
	}
	return result
}

// Compile folds identical sources before sorting, so case collisions cannot
// be resolved by map traversal order.
func Compile(mapping map[string]string) Compiled {
	c := Compiled{mapping: mapping}
	if len(mapping) == 0 {
		return c
	}
	c.exact = make(map[string]Result, len(mapping))
	wild := make(map[Pattern]Result)
	for source, target := range mapping {
		p, ok := Parse(source)
		if !ok {
			continue
		}
		if p.wildcard {
			wild[p] = wild[p].merge(target)
		} else {
			c.exact[p.prefix] = c.exact[p.prefix].merge(target)
		}
	}
	for pattern, result := range wild {
		c.patterns = append(c.patterns, indexedPattern{pattern: pattern, result: result})
	}
	slices.SortFunc(c.patterns, func(a, b indexedPattern) int { return b.pattern.Compare(a.pattern) })
	return c
}

// Mapping returns the original spellings for finite candidate enumeration.
func (c Compiled) Mapping() map[string]string { return maps.Clone(c.mapping) }

// Lookup resolves the highest ranked applicable source in a prepared table.
func (c Compiled) Lookup(requested string) Result {
	name := Normalize(requested)
	if v, ok := c.exact[name]; ok {
		return v
	}
	for _, rule := range c.patterns {
		if rule.pattern.Matches(name) {
			return rule.result
		}
	}
	return Result{Target: requested}
}

// ResolveTrimmedFallback exposes a single usable mapping to callers that
// already checked route eligibility. An ambiguous result has no target.
func ResolveTrimmedFallback(mapping map[string]string, requested string) (string, bool) {
	r := Lookup(mapping, requested)
	return r.Target, r.Matched
}

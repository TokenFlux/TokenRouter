package apikey

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing/modelmap"
)

// model_mapping.go validates Key model aliases, resolves request names, and
// enumerates aliases for available targets. Key aliases apply before group and
// provider model mapping. Validation trims configured names
// and permits one wildcard on the source, while runtime resolution
// gives exact names priority and then chooses the longest matching wildcard.
// Targets are returned once, so an alias pointing at another source is not
// resolved again.
//
// Model lists expose exact aliases only when their concrete targets appear in
// the supplied available models. Wildcard sources stay out of enumeration
// because they describe a range of names. Existing model order is retained
// after trimming, empty-name removal, and deduplication; eligible aliases are
// appended in lexical order with names already present omitted.

const (
	// Model mapping bounds limit rules examined at request time and fit source
	// and target names into the usage model field limits.
	MaxAPIKeyModelMappingRules = 100 // maximum Key redirect entries
	MaxAPIKeyModelNameRunes    = 100 // maximum model-name runes
)

// ErrInvalidAPIKeyModelMapping identifies malformed or oversized Key model
// redirect rules for service and HTTP validation.
var ErrInvalidAPIKeyModelMapping = infraerrors.BadRequest(
	"INVALID_API_KEY_MODEL_MAPPING",
	"invalid API key model mapping",
)

// NormalizeAPIKeyModelMapping validates rule counts and names and returns a
// fresh map of trimmed strings. Nil input produces an empty map; validation
// stops on an invalid rule, and map iteration determines which competing
// invalid entry is reported. Source matching ignores case, targets
// contain no wildcard, and this check does not establish runtime model
// availability.
func NormalizeAPIKeyModelMapping(mapping map[string]string) (map[string]string, error) {
	if len(mapping) > MaxAPIKeyModelMappingRules {
		return nil, fmt.Errorf("%w: at most %d rules are allowed", ErrInvalidAPIKeyModelMapping, MaxAPIKeyModelMappingRules)
	}

	normalized := make(map[string]string, len(mapping))
	seen := make(map[modelmap.Pattern]bool, len(mapping))
	for rawSource, rawTarget := range mapping {
		source := strings.TrimSpace(rawSource)
		target := strings.TrimSpace(rawTarget)
		if source == "" || target == "" {
			return nil, fmt.Errorf("%w: source and target are required", ErrInvalidAPIKeyModelMapping)
		}
		// Count Unicode characters so multibyte model names share the storage
		// length allowance with ASCII names rather than losing space to encoding.
		if utf8.RuneCountInString(source) > MaxAPIKeyModelNameRunes || utf8.RuneCountInString(target) > MaxAPIKeyModelNameRunes {
			return nil, fmt.Errorf("%w: model names must not exceed %d characters", ErrInvalidAPIKeyModelMapping, MaxAPIKeyModelNameRunes)
		}
		pattern, ok := modelmap.Parse(source)
		if !ok || !modelmap.Concrete(target) {
			return nil, fmt.Errorf("%w: invalid source pattern or target", ErrInvalidAPIKeyModelMapping)
		}
		if seen[pattern] {
			return nil, fmt.Errorf("%w: duplicate source", ErrInvalidAPIKeyModelMapping)
		}
		seen[pattern] = true
		if source == target {
			return nil, fmt.Errorf("%w: source and target must differ", ErrInvalidAPIKeyModelMapping)
		}
		normalized[source] = target
	}
	return normalized, nil
}

// ResolveModelMapping trims requestedModel and returns its single redirect
// result with a match flag. Empty input or rules returns the trimmed input with
// false; exact names precede the most specific matching wildcard, and
// targets are not resolved again.
func ResolveModelMapping(mapping map[string]string, requestedModel string) (string, bool) {
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" || len(mapping) == 0 {
		return requestedModel, false
	}
	result := modelmap.Lookup(mapping, requestedModel)
	return result.Target, result.Matched
}

// LookupModelMapping distinguishes ambiguous saved sources from an ordinary miss.
func (k *APIKey) LookupModelMapping(requestedModel string) modelmap.Result {
	name := strings.TrimSpace(requestedModel)
	if k == nil {
		return modelmap.Result{Target: name}
	}
	return modelmap.Lookup(k.ModelMapping, name)
}

// ResolveModelMapping exposes the eligible target to catalogue consumers.
func (k *APIKey) ResolveModelMapping(requestedModel string) (string, bool) {
	result := k.LookupModelMapping(requestedModel)
	return result.Target, result.Matched
}

// CloneModelMapping copies string rules into a newly allocated model mapping.
// Nil and empty inputs both produce a nonnil empty map; subsequent edits to the
// returned map do not affect its source.
func CloneModelMapping(mapping map[string]string) map[string]string {
	cloned := make(map[string]string, len(mapping))
	maps.Copy(cloned, mapping)
	return cloned
}

// ProjectModelNames reuses one index for alias visibility and metadata
// lookup. A concrete group spelling takes precedence over case variants.
// Only original group models can be destinations, never appended aliases.
func (k *APIKey) ProjectModelNames(models []string) ([]string, modelmap.Compiled) {
	if k == nil {
		return models, modelmap.Compiled{}
	}
	index := modelmap.Compile(k.ModelMapping)
	targets := make(map[string]bool, len(models))
	seen := make(map[string]bool, len(models)+len(k.ModelMapping))
	result := make([]string, 0, len(models)+len(k.ModelMapping))
	appendName := func(name string) {
		source := modelmap.Normalize(name)
		if source != "" && !seen[source] {
			seen[source] = true
			result = append(result, strings.TrimSpace(name))
		}
	}
	for _, model := range models {
		targets[strings.TrimSpace(model)] = true
		appendName(model)
	}
	for _, source := range slices.Sorted(maps.Keys(k.ModelMapping)) {
		if strings.Contains(source, "*") {
			continue
		}
		resolved := index.Lookup(source)
		if resolved.Matched && targets[resolved.Target] {
			appendName(source)
		}
	}
	return result, index
}

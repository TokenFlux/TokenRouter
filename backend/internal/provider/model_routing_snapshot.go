package provider

import (
	"maps"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/modelmap"
)

// model_routing_snapshot.go captures a private model mapping and optional
// effort-scoped overrides for subsequent request resolution.
// A request's model mapping stays fixed while its provider configuration can
// be edited elsewhere. Capturing the mappings detaches string entries from the
// source maps and pivots effort rules by canonical effort label so resolution
// looks up the request's effort slice directly before falling back to ordinary
// one-hop model aliases.

// ModelRoutingSnapshot retains copied model aliases and effort-scoped model
// overrides for subsequent request matching.
type ModelRoutingSnapshot struct {
	// mapping and effortMapping hold constructor-copied one-hop alias tables
	// read by ResolveForEffort. effortMapping is indexed by
	// canonical reasoning effort label to source-model pattern to target model.
	// A zero snapshot has nil tables and resolves requests as unmatched.
	mapping       map[string]string            // retained model alias mapping
	effortMapping map[string]map[string]string // canonical effort -> source -> target
}

// NewModelRoutingSnapshotWithEffort copies ordinary model mappings alongside
// effort-scoped overrides for request matching. Effort entries are pivoted by
// canonical effort label into independent nested maps, so later mutations to
// caller-owned maps cannot alter captured resolution results.
func NewModelRoutingSnapshotWithEffort(mapping map[string]string, effortMapping EffortModelMapping) ModelRoutingSnapshot {
	return ModelRoutingSnapshot{
		mapping:       maps.Clone(mapping),
		effortMapping: groupEffortMappingByEffort(effortMapping),
	}
}

// ResolveForEffort applies captured effort-scoped overrides before falling back
// to ordinary model mappings. A recognized nonblank effort checks its effort
// table first using ResolveMappedModel precedence; on miss or empty effort, it
// resolves against the ordinary mapping. The third return reports whether an
// effort-scoped rule produced the match.
func (s ModelRoutingSnapshot) ResolveForEffort(requested, effort string) (mapped string, matched bool, effortMatched bool) {
	normalized := protocol.NormalizeReasoningEffort(effort)
	if normalized != "" && len(s.effortMapping) > 0 {
		if subset := s.effortMapping[normalized]; len(subset) > 0 {
			if target, ok := modelmap.ResolveTrimmedFallback(subset, requested); ok {
				return target, true, true
			}
		}
	}
	target, ok := modelmap.ResolveTrimmedFallback(s.mapping, requested)
	return target, ok, false
}

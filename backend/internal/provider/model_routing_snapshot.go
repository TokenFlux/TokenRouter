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

// ModelRoutingSnapshot holds immutable per-effort and ordinary indexes.
type ModelRoutingSnapshot struct {
	base     modelmap.Compiled
	byEffort map[string]modelmap.Compiled
}

// NewModelRoutingSnapshotWithEffort isolates the snapshot from subsequent edits.
func NewModelRoutingSnapshotWithEffort(mapping map[string]string, effortMapping EffortModelMapping) ModelRoutingSnapshot {
	s := ModelRoutingSnapshot{base: modelmap.Compile(maps.Clone(mapping))}
	if grouped := groupEffortMappingByEffort(effortMapping); len(grouped) > 0 {
		s.byEffort = make(map[string]modelmap.Compiled, len(grouped))
		for effort, subset := range grouped {
			s.byEffort[effort] = modelmap.Compile(subset)
		}
	}
	return s
}

// Lookup returns the effective rule and whether it came from an effort table.
// Only an actual miss permits ordinary resolution.
func (s ModelRoutingSnapshot) Lookup(requested, effort string) (modelmap.Result, bool) {
	if len(s.byEffort) > 0 {
		if compiled, ok := s.byEffort[protocol.NormalizeReasoningEffort(effort)]; ok {
			if r := compiled.Lookup(requested); r.Matched || r.Conflict {
				return r, true
			}
		}
	}
	return s.base.Lookup(requested), false
}

// ResolveForEffort provides the target and match flags for admitted models.
func (s ModelRoutingSnapshot) ResolveForEffort(requested, effort string) (mapped string, matched bool, effortMatched bool) {
	result, scoped := s.Lookup(requested, effort)
	return result.Target, result.Matched, scoped && result.Matched
}

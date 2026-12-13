package ws

import (
	"errors"
	"strings"
	"sync"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// usage_decoder.go resolves reasoning selections for full and incremental
// Responses turns. Codex can keep a fixed effort at the root for prefix
// caching and send a configuration update once. Later deltas omit that
// update even though it remains active in the referenced history.
//
// Entry shares one synchronized response index across its provider attempts.
// Only a completed response can become a parent. Keeping the mode beside the
// ownership flag prevents a branch, a failed request or an unrelated turn
// from changing admission on another chain. The index retains canonical
// labels only, never the original request or its attachments.

// RequestUsageDecoder provides the same effective mode for WS policy,
// provider routing, first output timeouts and completion snapshots.
type RequestUsageDecoder struct {
	Codex bool // original Codex identity
	// history is shared by all transports of this authenticated connection.
	// A nil index selects ordinary per-request decoding for standalone adapters.
	history *responseHistory
}

// responseHistory binds successful response identities to their active overrides.
type responseHistory struct {
	mu   sync.RWMutex                 // guards reads and publication
	byID map[string]reasoningOverride // completed responses on this socket
}

// reasoningOverride holds the requested and accepted effort of an input update.
// The zero value records ownership without superseding a future root effort.
type reasoningOverride struct {
	requested string // canonical pre-policy label
	effective string // selected post-policy label
}

// lookup returns a detached selection and whether this connection owns id.
// Empty and foreign IDs cannot inherit reasoning from a preceding local turn.
func (d RequestUsageDecoder) lookup(id string) (reasoningOverride, bool) {
	if d.history == nil || id == "" {
		return reasoningOverride{}, false
	}
	d.history.mu.RLock()
	defer d.history.mu.RUnlock()
	state, ok := d.history.byID[id]
	return state, ok
}

// inherited resolves a delta against its named response. A fresh update or
// explicit hosted setting takes precedence. The root effort alone cannot
// override an earlier configuration item in the same replay history.
func (d RequestUsageDecoder) inherited(body []byte) (reasoningOverride, bool) {
	if d.history == nil {
		return reasoningOverride{}, false
	}
	parent, ok := d.lookup(payloadString(body, "previous_response_id"))
	if !ok || parent.effective == "" {
		return reasoningOverride{}, false
	}
	selected := openai.SelectedReasoning(body, d.Codex)
	return parent, selected.UpdatePath == "" && !selected.Hosted
}

// record publishes ownership and the accepted selection of a successful
// response in one critical section. Entry calls it before handing off
// completion. An update already contains any group rewrite, so inherit the
// accepted label without applying the same mapping again on the next delta.
//
// A full replay supplies its own last update. An incremental turn instead
// inherits from its named parent. Recording an empty selection still allows
// ordinary and warmup response IDs to pass the local ownership check.
func (d RequestUsageDecoder) record(id string, body []byte, requested *string) {
	id = strings.TrimSpace(id)
	if id == "" || d.history == nil {
		return
	}
	state, ok := d.inherited(body)
	if !ok {
		state = reasoningOverride{}
		selected := openai.SelectedReasoning(body, d.Codex)
		if selected.UpdatePath != "" {
			state.effective = protocol.NormalizeReasoningEffort(selected.Effort)
			if selected.Persistent() {
				state.effective = openai.PersistentEffort
			}
			state.requested = state.effective
			if requested != nil {
				state.requested = *requested
			}
		}
	}
	// Dedicated relays may read a continuation from the client while
	// completion publishes the response. Both properties must become visible together.
	d.history.mu.Lock()
	d.history.byID[id] = state
	d.history.mu.Unlock()
}

// inspect applies the inherited reasoning control before the frame is
// authorized. The raw client frame stays unchanged for strict prefix matching,
// provider dispatch and reconstruction by the HTTP bridge.
func (d RequestUsageDecoder) inspect(body []byte) (openai.ResponsesFeatures, error) {
	features, err := openai.InspectResponses(body, d.Codex)
	if err != nil {
		return features, err
	}
	if prior, ok := d.inherited(body); ok {
		features.Persistent = prior.effective == openai.PersistentEffort
		if features.Persistent && payloadString(body, "background") == "true" {
			return features, errors.New("background mode is unavailable for persistent reasoning")
		}
	}
	return features, nil
}

// InheritsEffort reports whether the effective effort belongs to a previously
// admitted update. Outbound effort stripping must leave the delta's root
// untouched because there is no current control to remove.
func (d RequestUsageDecoder) InheritsEffort(body []byte) bool {
	_, ok := d.inherited(body)
	return ok
}

// RoutingEffort selects the fixed effort for a provider mapping. Inherited
// Persistent has no rank, so it cannot select the pinned root's model rule.
func (d RequestUsageDecoder) RoutingEffort(body []byte) string {
	if prior, ok := d.inherited(body); ok {
		return protocol.NormalizeReasoningEffort(prior.effective)
	}
	return requeststate.ExtractRoutingReasoningEffort(body, protocol.ProtocolResponsesWebSocket)
}

// ServiceTier extracts the accepted tier for a turn's accounting snapshot. The
// shared extractor normalizes known aliases and returns nil for absent or empty
// metadata; the caller captures it after policy processing.
func (RequestUsageDecoder) ServiceTier(body []byte) *string {
	return requeststate.ExtractOpenAIServiceTierFromBody(body)
}

// ReasoningEffort extracts the recorded effort from the accepted request body.
// Its optional result follows the shared request-state reporting vocabulary.
// Callers retain requested effort separately when policy may change it.
func (d RequestUsageDecoder) ReasoningEffort(body []byte) *string {
	if prior, ok := d.inherited(body); ok {
		if prior.effective == openai.PersistentEffort {
			return &prior.effective
		}
		label := openai.NormalizeRecordedReasoningEffort(prior.effective)
		if label == "" {
			return nil
		}
		return &label
	}
	return requeststate.ResponsesEffort(body, d.Codex)
}

// RequestedReasoningEffort captures canonical client effort before model and
// policy rewriting. The optional value can retain an explicitly requested none,
// letting completion distinguish that choice from omitted request metadata.
func (d RequestUsageDecoder) RequestedReasoningEffort(body []byte) *string {
	if prior, ok := d.inherited(body); ok {
		return &prior.requested
	}
	return requeststate.RequestedResponsesEffort(body, d.Codex)
}

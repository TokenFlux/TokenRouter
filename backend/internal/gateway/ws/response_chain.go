package ws

import (
	"context"
	"errors"
	"strings"
	"sync"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// response_chain.go tracks completed response ownership and inherited reasoning
// overrides across turns on one authenticated WebSocket connection. Codex can
// pin a fixed effort at the root for prefix caching and send a configuration
// update once; later incremental deltas omit that update even though it remains
// active in the referenced history.
//
// Entry shares one synchronized ResponseChain across all provider attempts of a
// socket. Only completed responses enter the index, so failed turns or sibling
// branches cannot alter admission on another continuation chain. Storage retains
// compact canonical labels rather than raw payloads and evicts oldest entries in
// arrival order once maxConnResponseHistory is reached.

// maxConnResponseHistory bounds retained response metadata on one long-lived
// WebSocket connection so multi-hour agent sessions cannot grow without limit.
const maxConnResponseHistory = 2048

// ReasoningOverride holds the pre-policy and post-policy effort labels of a
// completed turn's configuration update. A zero value records connection
// ownership without superseding a later turn's root effort.
type ReasoningOverride struct {
	// Requested and Effective store detached canonical effort labels for one
	// completed response; both remain empty when no input update was active.
	Requested string // canonical pre-policy client label
	Effective string // accepted post-policy forwarding label
}

// ResponseChain binds completed response IDs on one WebSocket connection to
// their active reasoning overrides under bounded FIFO retention.
type ResponseChain struct {
	codex bool // recognized official Codex client identity
	limit int  // maximum retained response entries
	// mu serializes concurrent completion recording against next-turn admission
	// and continuation lookups on dedicated bidirectional relays.
	mu    sync.RWMutex                 // protects byID and order
	byID  map[string]ReasoningOverride // retained response overrides keyed by response ID
	order []string                     // insertion order for bounded FIFO eviction
}

// NewResponseChain constructs a connection-scoped response tracker with
// maxConnResponseHistory capacity and the handshake's Codex client flag.
func NewResponseChain(codex bool) *ResponseChain {
	return &ResponseChain{
		codex: codex,
		limit: maxConnResponseHistory,
		byID:  make(map[string]ReasoningOverride, 4),
	}
}

// Codex reports whether the owning WebSocket handshake identified an official
// Codex client. Nil receivers return false.
func (c *ResponseChain) Codex() bool {
	return c != nil && c.codex
}

// Owns reports whether id was completed earlier on this WebSocket connection
// and remains in the bounded local index.
func (c *ResponseChain) Owns(id string) bool {
	_, ok := c.Lookup(id)
	return ok
}

// Lookup returns the stored override and local-ownership flag for trimmed id.
// Nil receivers, blank IDs, and evicted or foreign IDs return false.
func (c *ResponseChain) Lookup(id string) (ReasoningOverride, bool) {
	id = strings.TrimSpace(id)
	if c == nil || id == "" {
		return ReasoningOverride{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, ok := c.byID[id]
	return state, ok
}

// Inherited resolves an incremental delta against its named previous_response_id.
// An explicit configuration update or hosted persistent deadline in body takes
// precedence over the parent; a pinned root effort alone does not.
func (c *ResponseChain) Inherited(body []byte) (ReasoningOverride, bool) {
	return c.inheritedWithCodex(body, c.Codex())
}

// inheritedWithCodex checks parent inheritance using the caller's combined
// Codex flag so standalone adapters can supply handshake identity.
func (c *ResponseChain) inheritedWithCodex(body []byte, codex bool) (ReasoningOverride, bool) {
	if c == nil {
		return ReasoningOverride{}, false
	}
	parent, ok := c.Lookup(payloadString(body, "previous_response_id"))
	if !ok || parent.Effective == "" {
		return ReasoningOverride{}, false
	}
	selected := openai.SelectedReasoning(body, codex)
	return parent, selected.UpdatePath == "" && !selected.Hosted
}

// InheritsEffort reports whether body inherits an active configuration update
// from its locally completed parent response.
func (c *ResponseChain) InheritsEffort(body []byte) bool {
	_, ok := c.Inherited(body)
	return ok
}

// Record publishes local ownership and any active update selection for a
// completed response under one lock acquisition. Re-recording an existing ID
// updates its stored override without duplicating its eviction slot, while new
// IDs evict the oldest retained response once capacity is full.
func (c *ResponseChain) Record(id string, body []byte, requested *string) {
	id = strings.TrimSpace(id)
	if c == nil || id == "" {
		return
	}
	state, ok := c.Inherited(body)
	if !ok {
		state = ReasoningOverride{}
		selected := openai.SelectedReasoning(body, c.codex)
		if selected.UpdatePath != "" {
			state.Effective = protocol.NormalizeReasoningEffort(selected.Effort)
			if selected.Persistent() {
				state.Effective = openai.PersistentEffort
			}
			state.Requested = state.Effective
			if requested != nil {
				state.Requested = strings.Clone(*requested)
			}
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.byID[id]; !exists {
		limit := c.limit
		if limit <= 0 {
			limit = maxConnResponseHistory
		}
		if len(c.byID) >= limit && len(c.order) > 0 {
			// Drop the oldest response ID before inserting a new turn so bounded
			// retention never grows past limit during long persistent sessions.
			oldest := c.order[0]
			delete(c.byID, oldest)
			c.order[0] = ""
			c.order = c.order[1:]
		}
		c.order = append(c.order, strings.Clone(id))
	}
	c.byID[id] = state
}

// Inspect validates turn features for body, attaches Lite and Codex transport
// flags, and applies any inherited parent reasoning mode without mutating the
// raw client frame.
func (c *ResponseChain) Inspect(body []byte) (openai.ResponsesFeatures, error) {
	codex := c.Codex()
	features, err := openai.InspectResponses(body, codex)
	if err != nil {
		return features, err
	}
	features.Lite = (gatewayimage.ImageIntentPolicy{}).IsOpenAIResponsesLiteWebSocketPayload(body)
	if prior, ok := c.Inherited(body); ok {
		features.InheritedEffort = true
		features.Persistent = prior.Effective == openai.PersistentEffort
		if features.Persistent && payloadString(body, "background") == "true" {
			return features, errors.New("background mode is unavailable for persistent reasoning")
		}
	}
	return features, nil
}

// RoutingEffort resolves the canonical fixed effort used by provider
// effort_model_mapping rules. Inherited Persistent has no fixed rank and
// returns empty so the delta's pinned root cannot select a ranked model rule.
func (c *ResponseChain) RoutingEffort(body []byte, codex bool) string {
	codex = codex || c.Codex()
	if prior, ok := c.inheritedWithCodex(body, codex); ok {
		return protocol.NormalizeReasoningEffort(prior.Effective)
	}
	ctx := requeststate.WithResponsesFeatures(context.Background(), openai.ResponsesFeatures{Codex: codex})
	return requeststate.ExtractRoutingReasoningEffortForContext(ctx, body, protocol.ProtocolResponsesWebSocket)
}

// ReasoningEffort resolves the post-policy recorded effort label for usage
// accounting, honoring inherited updates before inspecting body.
func (c *ResponseChain) ReasoningEffort(body []byte, codex bool) *string {
	codex = codex || c.Codex()
	if prior, ok := c.inheritedWithCodex(body, codex); ok {
		if prior.Effective == openai.PersistentEffort {
			effort := prior.Effective
			return &effort
		}
		label := openai.NormalizeRecordedReasoningEffort(prior.Effective)
		if label == "" {
			return nil
		}
		return &label
	}
	return requeststate.ResponsesEffort(body, codex)
}

// RequestedReasoningEffort resolves the pre-policy client effort label for
// usage accounting, returning nil when an inherited entry carried an empty
// requested label.
func (c *ResponseChain) RequestedReasoningEffort(body []byte, codex bool) *string {
	codex = codex || c.Codex()
	if prior, ok := c.inheritedWithCodex(body, codex); ok {
		if prior.Requested == "" {
			return nil
		}
		requested := prior.Requested
		return &requested
	}
	return requeststate.RequestedResponsesEffort(body, codex)
}

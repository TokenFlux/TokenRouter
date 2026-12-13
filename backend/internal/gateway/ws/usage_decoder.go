package ws

import "github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"

// usage_decoder.go extracts WebSocket request accounting metadata through
// shared request-state decoders and an optional connection ResponseChain.
// Turn accounting keeps accepted service tier and recorded reasoning effort
// separate from the client's requested effort. Delegating continuation lookups
// to ResponseChain keeps WS completion snapshots aligned with HTTP aliases,
// presence rules, and inherited configuration updates.

// RequestUsageDecoder extracts per-turn accounting metadata and routing effort
// using the handshake's Codex flag and optional connection ResponseChain.
type RequestUsageDecoder struct {
	Codex bool           // recognized official Codex client identity
	Chain *ResponseChain // optional connection-scoped response history
}

// InheritsEffort reports whether body inherits an active configuration update
// from its locally completed parent response.
func (d RequestUsageDecoder) InheritsEffort(body []byte) bool {
	return d.Chain.InheritsEffort(body)
}

// RoutingEffort resolves the canonical fixed effort used for provider model
// mapping on body.
func (d RequestUsageDecoder) RoutingEffort(body []byte) string {
	return d.Chain.RoutingEffort(body, d.Codex)
}

// ServiceTier extracts the accepted tier for a turn's accounting snapshot. The
// shared extractor normalizes known aliases and returns nil for absent or empty
// tier metadata.
func (RequestUsageDecoder) ServiceTier(body []byte) *string {
	return requeststate.ExtractOpenAIServiceTierFromBody(body)
}

// ReasoningEffort extracts the recorded effort from the accepted request body.
// Its optional result follows the shared request-state reporting vocabulary.
// Callers retain requested effort separately when policy may change it.
func (d RequestUsageDecoder) ReasoningEffort(body []byte) *string {
	return d.Chain.ReasoningEffort(body, d.Codex)
}

// RequestedReasoningEffort captures canonical client effort before model and
// policy rewriting. The optional value can retain an explicitly requested none,
// letting completion distinguish that choice from omitted request metadata.
func (d RequestUsageDecoder) RequestedReasoningEffort(body []byte) *string {
	return d.Chain.RequestedReasoningEffort(body, d.Codex)
}

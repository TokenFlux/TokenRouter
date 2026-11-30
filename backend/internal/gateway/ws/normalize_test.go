package ws

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// codexNormalizePort supplies the minimal RequestPort callbacks needed to test
// subsequent-turn Codex standalone output normalization in RequestNormalizer.
type codexNormalizePort struct {
	RequestPort // unused policy callbacks
}

// PromptReplace returns the supplied frame bytes unchanged.
func (codexNormalizePort) PromptReplace(_ context.Context, body []byte) []byte { return body }

// RequestedEffort returns nil when no effort capture is needed for the test.
func (codexNormalizePort) RequestedEffort([]byte, string) *string { return nil }

// Reasoning passes the frame through unchanged.
func (codexNormalizePort) Reasoning(body []byte, _ string) ([]byte, error) { return body, nil }

// IsLite reports false for standard Responses turns.
func (codexNormalizePort) IsLite([]byte) bool { return false }

// Compatibility reports no provider compatibility edits.
func (codexNormalizePort) Compatibility(body []byte, _ bool) ([]byte, bool, error) {
	return body, false, nil
}

// Models returns the client model verbatim as both routing and upstream model.
func (codexNormalizePort) Models(_ int, model string, _ []byte) (string, string, error) {
	return model, model, nil
}

// ClassifyPrevious returns an empty kind for frames without continuation IDs.
func (codexNormalizePort) ClassifyPrevious(string) string { return "" }

// ModelAttributes returns the frame unchanged.
func (codexNormalizePort) ModelAttributes(_ context.Context, _ int, _ string, body []byte) ([]byte, error) {
	return body, nil
}

// TurnMetadata returns empty so client_metadata stays untouched.
func (codexNormalizePort) TurnMetadata() string { return "" }

// ScopeIdentity reports no identity mutation.
func (codexNormalizePort) ScopeIdentity(body []byte) ([]byte, bool, error) {
	return body, false, nil
}

// ImagePolicy returns default permissions with no bridge or strip action.
func (codexNormalizePort) ImagePolicy(context.Context, []byte) ImagePolicy { return ImagePolicy{} }

// StripSparkImages reports no image stripping.
func (codexNormalizePort) StripSparkImages(body []byte, _ string) ([]byte, bool, error) {
	return body, false, nil
}

// ImageIntent reports no image intent and preserves body.
func (codexNormalizePort) ImageIntent(_, _ string, body []byte) ([]byte, bool, bool) {
	return body, false, false
}

// FastPolicy returns the frame unchanged with no policy block.
func (codexNormalizePort) FastPolicy(_ context.Context, _ int, _ string, body []byte, _ bool) ([]byte, *PolicyBlocked, error) {
	return body, nil, nil
}

// Log discards normalization diagnostic strings.
func (codexNormalizePort) Log(string) {}

// TestRequestNormalizerCodexStandaloneFollowupTurn sends a subsequent
// WebSocket response.create turn containing a missing-call-ID tool output.
// Official Codex sessions must rewrite it into a user message, while non-Codex
// sessions leave the input unchanged.
func TestRequestNormalizerCodexStandaloneFollowupTurn(t *testing.T) {
	frame := []byte(`{"type":"response.create","model":"gpt-6.2-astra","input":[{"type":"function_call_output","namespace":"codex_tui","name":"goal_objective","call_id":null,"output":"Keep going"}]}`)

	codexNorm := &RequestNormalizer{
		State:   &IngressState{},
		Options: NormalizeOptions{ProviderID: 1, Codex: true},
		Port:    codexNormalizePort{},
	}
	codexPayload, err := codexNorm.Normalize(context.Background(), frame, true, 2)
	require.NoError(t, err)
	require.Contains(t, string(codexPayload.PayloadRaw), `"role":"user"`)
	require.NotContains(t, string(codexPayload.PayloadRaw), `"function_call_output"`)

	plainNorm := &RequestNormalizer{
		State:   &IngressState{},
		Options: NormalizeOptions{ProviderID: 1, Codex: false},
		Port:    codexNormalizePort{},
	}
	plainPayload, err := plainNorm.Normalize(context.Background(), frame, true, 2)
	require.NoError(t, err)
	require.Contains(t, string(plainPayload.PayloadRaw), `"function_call_output"`)
}

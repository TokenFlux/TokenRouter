package openaiforward

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
)

// stubPreludePorts records legacy and IR client-tool prelude invocations while
// satisfying PreludePorts and IRClientToolPreludePorts for unit tests.
type stubPreludePorts struct {
	useIR          bool   // UseIRClientToolAdaptation return value
	mappedModel    string // MappedModel override when non-empty
	legacyCalled   int    // AdaptClientTools call count
	irNeedsCalled  int    // NeedsClientToolAdaptationIR call count
	irAdaptCalled  int    // AdaptClientToolsIR call count
	lastIRModel    string // model passed to NeedsClientToolAdaptationIR and AdaptClientToolsIR
	adaptedPayload []byte // replacement payload returned by adaptation
}

// BlockGroupImages returns false so test payloads skip local image blocking.
func (*stubPreludePorts) BlockGroupImages() bool { return false }

// Begin is a no-op attempt observation hook for prelude unit tests.
func (*stubPreludePorts) Begin() {}

// ClearMappings is a no-op mapping reset hook for prelude unit tests.
func (*stubPreludePorts) ClearMappings() {}

// PrepareIdentity succeeds without mutating Codex identity state.
func (*stubPreludePorts) PrepareIdentity(context.Context) error { return nil }

// MatchTLS returns an empty TLS fingerprint match result.
func (*stubPreludePorts) MatchTLS() egress.TLSFingerprintRouterMatchResult {
	return egress.TLSFingerprintRouterMatchResult{}
}

// ClientAllowed admits all test requests.
func (*stubPreludePorts) ClientAllowed(context.Context, egress.TLSFingerprintRouterMatchResult, []byte) (bool, string) {
	return true, ""
}

// Reject is a no-op local rejection writer for valid prelude test inputs.
func (*stubPreludePorts) Reject(Rejection) {}

// LiteHeader disables Responses Lite normalization in prelude unit tests.
func (*stubPreludePorts) LiteHeader() bool { return false }

// LitePayload returns input bytes unchanged.
func (*stubPreludePorts) LitePayload(b []byte) ([]byte, bool, string, error) {
	return b, false, "", nil
}

// Transport selects HTTP SSE transport for test preparation.
func (*stubPreludePorts) Transport() TransportDecision {
	return TransportDecision{Transport: "http_sse", Reason: "test"}
}

// CompactPath reports non-Compact Responses preparation.
func (*stubPreludePorts) CompactPath() bool { return false }

// FlattenRequired disables OAuth namespace flattening in API Key prelude tests.
func (*stubPreludePorts) FlattenRequired(TransportDecision, bool, bool) bool { return false }

// Flatten returns input bytes unchanged.
func (*stubPreludePorts) Flatten(b []byte) ([]byte, error) { return b, nil }

// StripNamespacesRequired disables input namespace stripping in DeepSeek tests.
func (*stubPreludePorts) StripNamespacesRequired(TransportDecision, bool) bool { return false }

// KeepNamespaces reports false when namespace stripping is disabled.
func (*stubPreludePorts) KeepNamespaces(TransportDecision, bool, bool) bool { return false }

// AdaptClientTools records legacy adaptation calls and returns adaptedPayload.
func (s *stubPreludePorts) AdaptClientTools([]byte) ([]byte, error) {
	s.legacyCalled++
	return s.adaptedPayload, nil
}

// BindMessagesBridge ignores Messages-bridge markers in prelude unit tests.
func (*stubPreludePorts) BindMessagesBridge(bool) {}

// CodexClient reports false for generic API Key clients.
func (*stubPreludePorts) CodexClient() bool { return false }

// ImageToolPolicy returns an empty policy string.
func (*stubPreludePorts) ImageToolPolicy() string { return "" }

// ObserveTransport ignores transport diagnostics in prelude unit tests.
func (*stubPreludePorts) ObserveTransport(TransportDecision, string, bool) {}

// MappedModel returns mappedModel when set, or echoes model otherwise.
func (s *stubPreludePorts) MappedModel(model string) string {
	if s.mappedModel != "" {
		return s.mappedModel
	}
	return model
}

// UseIRClientToolAdaptation returns s.useIR to select between IR and legacy branches.
func (s *stubPreludePorts) UseIRClientToolAdaptation() bool { return s.useIR }

// NeedsClientToolAdaptationIR records the resolved model and reports true.
func (s *stubPreludePorts) NeedsClientToolAdaptationIR(_ context.Context, model string, _ []byte) bool {
	s.irNeedsCalled++
	s.lastIRModel = model
	return true
}

// AdaptClientToolsIR records the resolved model and returns adaptedPayload.
func (s *stubPreludePorts) AdaptClientToolsIR(_ context.Context, model string, _ []byte) ([]byte, error) {
	s.irAdaptCalled++
	s.lastIRModel = model
	return s.adaptedPayload, nil
}

// TestPreparePrelude_SwitchesBetweenLegacyAndIRClientToolAdaptation verifies
// that PreparePrelude routes EncodeResponsesClientTools API Key requests to
// legacy AdaptClientTools when UseIRConversion is disabled and to
// IRClientToolPreludePorts with the mapped model when enabled.
func TestPreparePrelude_SwitchesBetweenLegacyAndIRClientToolAdaptation(t *testing.T) {
	body := []byte(`{"model":"ds-alias","tools":[{"type":"custom","name":"exec"}],"input":"hi"}`)
	adapted := []byte(`{"model":"ds-alias","tools":[{"type":"function","name":"exec","parameters":{"type":"object"}}],"input":"hi"}`)
	profile := Profile{
		Platform:                   "deepseek",
		Type:                       "apikey",
		APIKey:                     true,
		EncodeResponsesClientTools: true,
	}

	legacyPorts := &stubPreludePorts{useIR: false, mappedModel: "deepseek-chat", adaptedPayload: adapted}
	gotLegacy, err := PreparePrelude(context.Background(), body, profile, legacyPorts)
	require.NoError(t, err)
	require.Equal(t, 1, legacyPorts.legacyCalled)
	require.Zero(t, legacyPorts.irNeedsCalled)
	require.Zero(t, legacyPorts.irAdaptCalled)
	require.Equal(t, adapted, gotLegacy.Body)
	require.Empty(t, gotLegacy.SanitizedToolSchemasPlatform)

	irPorts := &stubPreludePorts{useIR: true, mappedModel: "deepseek-chat", adaptedPayload: adapted}
	gotIR, err := PreparePrelude(context.Background(), body, profile, irPorts)
	require.NoError(t, err)
	require.Zero(t, irPorts.legacyCalled)
	require.Equal(t, 1, irPorts.irNeedsCalled)
	require.Equal(t, 1, irPorts.irAdaptCalled)
	require.Equal(t, "deepseek-chat", irPorts.lastIRModel)
	require.Equal(t, adapted, gotIR.Body)
	require.Empty(t, gotIR.SanitizedToolSchemasPlatform)
}

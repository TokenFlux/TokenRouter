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

// BlockGroupImages returns false so test payloads skip local group image blocking.
func (*stubPreludePorts) BlockGroupImages() bool { return false }

// Begin is a no-op attempt observation hook for prelude unit tests.
func (*stubPreludePorts) Begin() {}

// ClearMappings is a no-op mapping reset hook for prelude unit tests.
func (*stubPreludePorts) ClearMappings() {}

// PrepareIdentity succeeds immediately without mutating request Codex identity state in tests.
func (*stubPreludePorts) PrepareIdentity(context.Context) error { return nil }

// MatchTLS returns an empty TLS fingerprint router match result for prelude tests.
func (*stubPreludePorts) MatchTLS() egress.TLSFingerprintRouterMatchResult {
	return egress.TLSFingerprintRouterMatchResult{}
}

// ClientAllowed admits every incoming test request without returning a client policy error.
func (*stubPreludePorts) ClientAllowed(context.Context, egress.TLSFingerprintRouterMatchResult, []byte) (bool, string) {
	return true, ""
}

// Reject is a no-op local rejection writer for valid prelude test inputs.
func (*stubPreludePorts) Reject(Rejection) {}

// LiteHeader disables Responses Lite header normalization in prelude unit tests.
func (*stubPreludePorts) LiteHeader() bool { return false }

// LitePayload returns the supplied request bytes unchanged with no rejection parameter.
func (*stubPreludePorts) LitePayload(b []byte) ([]byte, bool, string, error) {
	return b, false, "", nil
}

// Transport selects standard HTTP SSE transport for prelude unit test preparation.
func (*stubPreludePorts) Transport() TransportDecision {
	return TransportDecision{Transport: "http_sse", Reason: "test"}
}

// CompactPath reports false so PreparePrelude runs ordinary non-Compact tool preparation.
func (*stubPreludePorts) CompactPath() bool { return false }

// FlattenRequired disables OAuth namespace flattening in API Key prelude tests.
func (*stubPreludePorts) FlattenRequired(TransportDecision, bool, bool) bool { return false }

// Flatten returns the supplied request bytes unchanged when namespace flattening is skipped.
func (*stubPreludePorts) Flatten(b []byte) ([]byte, error) { return b, nil }

// StripNamespacesRequired disables historical input namespace stripping in DeepSeek prelude tests.
func (*stubPreludePorts) StripNamespacesRequired(TransportDecision, bool) bool { return false }

// KeepNamespaces reports false when historical input namespace stripping is disabled.
func (*stubPreludePorts) KeepNamespaces(TransportDecision, bool, bool) bool { return false }

// AdaptClientTools increments legacyCalled and returns s.adaptedPayload for legacy branch assertions.
func (s *stubPreludePorts) AdaptClientTools([]byte) ([]byte, error) {
	s.legacyCalled++
	return s.adaptedPayload, nil
}

// BindMessagesBridge ignores Messages-bridge context markers in prelude unit tests.
func (*stubPreludePorts) BindMessagesBridge(bool) {}

// CodexClient reports false so PreparePrelude treats the caller as a generic API Key client.
func (*stubPreludePorts) CodexClient() bool { return false }

// ImageToolPolicy returns an empty explicit image-generation tool policy string for tests.
func (*stubPreludePorts) ImageToolPolicy() string { return "" }

// ObserveTransport ignores resolved transport mode diagnostics in prelude unit tests.
func (*stubPreludePorts) ObserveTransport(TransportDecision, string, bool) {}

// MappedModel returns s.mappedModel when configured, or echoes model unchanged otherwise.
// PreparePrelude passes this resolved upstream model name into IR client-tool lowering.
func (s *stubPreludePorts) MappedModel(model string) string {
	if s.mappedModel != "" {
		return s.mappedModel
	}
	return model
}

// UseIRClientToolAdaptation returns s.useIR to select between IR and legacy prelude branches.
func (s *stubPreludePorts) UseIRClientToolAdaptation() bool { return s.useIR }

// NeedsClientToolAdaptationIR increments irNeedsCalled, records model, and reports true.
func (s *stubPreludePorts) NeedsClientToolAdaptationIR(_ context.Context, model string, _ []byte) bool {
	s.irNeedsCalled++
	s.lastIRModel = model
	return true
}

// AdaptClientToolsIR increments irAdaptCalled, records model, and returns s.adaptedPayload.
func (s *stubPreludePorts) AdaptClientToolsIR(_ context.Context, model string, _ []byte) ([]byte, error) {
	s.irAdaptCalled++
	s.lastIRModel = model
	return s.adaptedPayload, nil
}

// TestPreparePrelude_SwitchesBetweenLegacyAndIRClientToolAdaptation prepares
// compatible API Key Responses requests that require client-tool encoding with
// UseIRConversion disabled and enabled. It verifies legacy AdaptClientTools
// selection when disabled and mapped-model IRClientToolPreludePorts delegation
// with schema-cache invalidation when enabled.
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

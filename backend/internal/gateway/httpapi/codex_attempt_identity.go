package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// codex_attempt_identity.go stages the current provider identity and fingerprint
// for an outbound attempt. Provider ID checks keep a retry on another provider
// from using the previous attempt's headers or body metadata.

// Codex context keys keep credential-source records and fingerprint IDs separate
// so each attempt can replace one staging value through its own preparation step.
const (
	codexIdentityStateKey    = "openai_codex_provider_identity_source" // credential-source record key
	codexFingerprintStateKey = "codex_fingerprint_ids"                 // staged fingerprint object key
)

type (
	// codexIdentityState retains the credential-source record selected for one attempt.
	codexIdentityState struct {
		// source references the selected ExecutionProvider record. Preparation stores
		// that view directly so identity consumers read the same credential-source object.
		source *provider.Record
	}
	// codexFingerprintState holds the fingerprint object shared by attempt header and body rewriting.
	codexFingerprintState struct {
		// ids is the staged pointer, including nil to clear a prior attempt.
		// Body metadata rewriting can capture its original session value on this object.
		ids *openai.FingerprintIDs
	}
)

// PrepareCodexIdentity replaces any identity left by an earlier attempt.
func PrepareCodexIdentity(c *gin.Context, value *gatewayadapter.ExecutionProvider) {
	record := value.View()
	if c != nil {
		c.Set(codexIdentityStateKey, codexIdentityState{source: record})
	}
}

// CodexIdentityRecord returns the staged credential source or the supplied fallback.
// Nil contexts, absent or mistyped state, and nil staged records use fallback.
// The selected record is shared with attempt preparation and is returned directly.
func CodexIdentityRecord(c *gin.Context, fallback *provider.Record) *provider.Record {
	if c != nil {
		if value, ok := c.Get(codexIdentityStateKey); ok {
			if state, ok := value.(codexIdentityState); ok && state.source != nil {
				return state.source
			}
		}
	}
	return fallback
}

// StageCodexFingerprintIDs replaces staged IDs, including with nil, so failover uses the current provider.
// A nil context is ignored. The pointer is stored directly for header and
// body consumers to share one attempt's identity and original-body-session capture state.
// Callers serialize body rewrites sharing this object because original-session
// capture mutates its fields without an internal lock.
func StageCodexFingerprintIDs(c *gin.Context, ids *openai.FingerprintIDs) {
	if c != nil {
		c.Set(codexFingerprintStateKey, codexFingerprintState{ids: ids})
	}
}

// StagedCodexFingerprintIDs returns staged IDs eligible for the supplied Codex provider.
// Missing state or a different provider ID returns nil.
func StagedCodexFingerprintIDs(c *gin.Context, value *provider.Record) *openai.FingerprintIDs {
	if c == nil || value == nil || !value.UsesOpenAICodexProtocol() {
		return nil
	}
	stored, ok := c.Get(codexFingerprintStateKey)
	if !ok {
		return nil
	}
	state, ok := stored.(codexFingerprintState)
	if !ok || state.ids == nil {
		return nil
	}
	ids := state.ids
	if ids.ProviderID != value.ID {
		return nil
	}
	return ids
}

// ApplyStagedCodexFingerprintHeaders writes eligible staged identity into outbound headers.
// The upstream helper tolerates nil headers or IDs. Callers apply this after
// forwarding inbound headers and before enforcing the final Codex provider identity.
func ApplyStagedCodexFingerprintHeaders(c *gin.Context, value *provider.Record, h http.Header) {
	openai.ApplyCodexFingerprintHeaders(h, StagedCodexFingerprintIDs(c, value))
}

// ApplyStagedCodexFingerprintClientMetadata rewrites body identity with eligible staged IDs.
// It returns whether the upstream helper modified metadata or prompt_cache_key.
// Body and captured original-session state can change, so callers use the same
// staged fingerprint object for the corresponding outbound headers.
func ApplyStagedCodexFingerprintClientMetadata(c *gin.Context, value *provider.Record, body map[string]any) bool {
	return openai.ApplyCodexFingerprintClientMetadata(body, StagedCodexFingerprintIDs(c, value))
}

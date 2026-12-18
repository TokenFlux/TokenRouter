package provider

import "github.com/TokenFlux/TokenRouter/internal/protocol"

// text_profile.go captures text endpoint capabilities for one attempt.
// These values contain no credential bytes and can be shared across the
// source preparation and selected target adapter.

// Profile contains the selected provider's resolved protocol capabilities.
type Profile struct {
	// Platform is the upstream platform; Name is the configured provider name;
	// Type is the credential type.
	Platform, Name, Type string
	// ImageResponsesModel supplies the text driver only when adapting an image-only
	// top-level model. Explicit text models keep their separately resolved identity.
	ImageResponsesModel string
	UsesCodex           bool // Codex protocol selection flag
	// HTTPContinuation retains upstream response references on admitted native
	// HTTP Responses routes after the caller has validated ownership and affinity.
	HTTPContinuation bool
	// OpenAI identifies the platform; OAuth identifies OAuth credentials;
	// OAuthLike includes compatible credential types; APIKey identifies API Key
	// credentials.
	OpenAI, OAuth, OAuthLike, APIKey bool
	// Upstream is resolved before protocol-specific preparation. Unplanned
	// compatibility calls may still need the legacy provider preference.
	Upstream                                                          protocol.ProtocolID
	Grok, EncodeResponsesClientTools, StatelessResponses, Passthrough bool
}

// MessagesProfile identifies provider credentials for conversion.
type MessagesProfile struct {
	Profile       // platform and credential capabilities
	ID      int64 // selected provider identifier
	// GrokOAuth identifies Grok OAuth credentials.
	GrokOAuth bool
}

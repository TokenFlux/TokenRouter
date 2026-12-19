package capability

import (
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// route.go selects a provider protocol from native capabilities and permitted
// conversion targets.
// A provider's enabled protocols declare possible upstream paths, and
// authentication limits which of those declarations are usable. Native
// execution wins before conversion, so explicit conversion restrictions cannot
// suppress an enabled valid native route.
//
// Missing source entries use the shared automatic target order; present empty
// entries require native execution, and populated entries preserve the
// configured conversion order. The result describes one protocol step; the
// surrounding request flow still validates models, admission, and execution
// eligibility.

// ProviderProtocols contains the credential-free inputs needed to evaluate one
// candidate's protocol route.
type ProviderProtocols struct {
	// Platform, Type, and AuthMode jointly select native protocol options and
	// conversion eligibility. Enabled is the saved selection that narrows those
	// supported options for this candidate.
	//
	// Platform: configured provider platform. Type: provider authentication type.
	// AuthMode: OpenAI authentication mode.
	Platform, Type, AuthMode string
	Enabled                  []protocol.ProtocolID // configured enabled upstream protocols
}

// ResolveRoute returns the preferred upstream protocol for one provider and
// client source, or false when no permitted path exists. Native execution
// requires both an enabled declaration and an option supported by the platform
// and authentication.
//
// For conversions, an absent source key selects automatic targets, an empty
// list permits none, and a populated list is tested in order. Callers narrow
// enabled protocols for their final model before invoking this decision. Client
// admission and model whitelist checks surround this selection.
func ResolveRoute(provider ProviderProtocols, source protocol.ProtocolID, fallbacks map[protocol.ProtocolID][]protocol.ProtocolID) (protocol.ProtocolID, bool) {
	return ResolveRouteForIntent(provider, source, fallbacks, protocol.ImageIntent{})
}

// ResolveRouteForIntent intersects a single-step protocol route with the request
// operation. GenerateContent shares an entry between text and image operations.
// Only an explicit (or model-confirmed) image intent can admit Images targets.
func ResolveRouteForIntent(provider ProviderProtocols, source protocol.ProtocolID, fallbacks map[protocol.ProtocolID][]protocol.ProtocolID, intent protocol.ImageIntent) (protocol.ProtocolID, bool) {
	enabled := provider.Enabled
	if source == protocol.ProtocolImagesEdits || source == protocol.ProtocolImagesGenerations {
		intent.Explicit = true
		intent.Edit = source == protocol.ProtocolImagesEdits
	}
	if slices.Contains(enabled, source) && slices.Contains(NativeProtocolOptions(provider.Platform, provider.Type, provider.AuthMode), source) {
		if intent.Explicit && provider.Platform == PlatformGrok && (intent.Mask || intent.GIF || intent.Preview) {
			return "", false
		}
		return source, true
	}
	// Absence means automatic matching; preserving a configured empty list lets
	// administrators require native execution even when converters exist.
	targets, configured := fallbacks[source]
	if !configured {
		targets = AutomaticProtocolFallbackTargets(source)
	}
	for _, target := range targets {
		if !intentAllowsTarget(provider, source, target, intent) {
			continue
		}
		if slices.Contains(enabled, target) && SupportsProtocolConversion(provider.Platform, provider.Type, provider.AuthMode, source, target) {
			return target, true
		}
	}
	return "", false
}

// intentAllowsTarget excludes text-only routes and prevents dropping hard
// image constraints. OAuth's Images adapter can preserve masks and animation,
// while a Gemini image request uses that adapter directly in one step.
func intentAllowsTarget(provider ProviderProtocols, source, target protocol.ProtocolID, intent protocol.ImageIntent) bool {
	if !intent.Explicit {
		return target != protocol.ProtocolImagesGenerations && target != protocol.ProtocolImagesEdits
	}
	switch source {
	case protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits:
		if target == protocol.ProtocolOpenAIResponses {
			return true
		}
		return target == protocol.ProtocolGeminiGenerateContent && !intent.Mask && !intent.GIF && !intent.Preview && !intent.Remote && intent.Count <= 1
	case protocol.ProtocolGeminiGenerateContent:
		if intent.Mask || intent.GIF || intent.Preview || intent.Remote || intent.Count > 1 {
			return false
		}
		if target == protocol.ProtocolOpenAIResponses {
			return provider.Platform == PlatformOpenAI && provider.Type == ProviderTypeOAuth
		}
		return (intent.Edit && target == protocol.ProtocolImagesEdits) || (!intent.Edit && target == protocol.ProtocolImagesGenerations)
	default:
		return false
	}
}

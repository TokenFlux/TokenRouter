package modelrules

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// media.go selects fallback image and video parameters for registered model
// families when catalog or supplement metadata leaves media fields unset.
// Media parameter support primarily comes from modelcatalog and supplements,
// while these registrations fill remaining gaps for unbundled or offline models
// and allow OpenAI-compatible relays to inherit registered Gemini or Grok
// author media defaults before wire-adapter restrictions run.

// MediaForModel returns fallback parameters implemented by the media adapters
// for a normalized model identity. Unknown platform or model choices return
// nil, allowing callers to distinguish missing registration from empty
// capabilities. OpenAI-compatible routes additionally check registered Gemini
// and Grok model identities when no OpenAI family registration matches.
func MediaForModel(platform, model string) *modelcatalog.MediaCapabilities {
	model = strings.TrimPrefix(normalize(model), "models/")
	if prefix, bare, ok := strings.Cut(model, "/"); ok && (prefix == "openai" || prefix == "google" || prefix == "xai") {
		model = bare
	}
	switch platform {
	case "openai":
		if media := openaiMedia(model); media != nil {
			return media
		}
		if media := geminiMedia(model); media != nil {
			return media
		}
		return grokMedia(model)
	case "grok":
		return grokMedia(model)
	case "gemini", "antigravity":
		return geminiMedia(model)
	default:
		return nil
	}
}

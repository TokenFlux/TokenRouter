package modelrules

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// platform.go combines service policies with model encoding rules and protocol
// adapter restrictions for resolved routes.
// Model metadata and request encoding rules have different sources. Catalog
// and supplement attributes describe the complete model and take precedence
// over code-level media registrations. Model encoding rules select sampling
// conditions and payload restrictions, while service policies supply
// authentication restrictions, converted thinking limits, and fill-missing
// media defaults before administrator overrides can replace attribute fields.
//
// Adapter restrictions apply after those overrides because the chosen
// converter still determines which modalities and media parameters it can
// represent on the wire. Antigravity converted requests reserve output room
// for thinking, and Ollama cap settings select an output clamping rule.
// Execution rules remain separate from the attribute patches, allowing request
// encoders to interpret aliases, dropped fields, and signatures alongside the
// resolved capability values.

// Platform token defaults supply converted Antigravity thinking/output limits
// and the initial Ollama output parameter cap.
const (
	AntigravityAdaptiveBudget       = 24576 // tokens
	AntigravityDefaultOutputLimit   = 64000 // tokens
	AntigravityNonClaudeOutputLimit = 65000 // tokens
	OllamaDefaultOutputLimit        = 65535 // tokens
)

// applyPlatform patches attributes and encoding rules for the detected
// service and route. It normalizes metadata lookup spellings locally, while
// retaining the target's outbound model and resolved protocol identifiers.
//
// Model encoding rules run before service authentication and endpoint variants
// select their own sampling, thinking, signature, and media behavior. Platform
// attribute sources are recorded when the patch is merged; later administrator
// overrides can replace them before adapter restrictions run. Nonpositive
// Ollama caps leave the output clamping rule disabled.
// @project-doc docs/interfaces/model_catalog_and_marketplace.md#model_attributes
func (r *Resolution) applyPlatform() {
	t := r.Target
	author, model := t.modelEncodingIdentity()
	patch := modelcatalog.Attributes{}
	conditions := modelcatalog.ParameterConditions{}
	r.applyModelEncoding(&patch, conditions)
	switch t.servicePlatform() {
	case "openai":
		r.applyOpenAIAccess(model, &patch)
	case "anthropic":
		r.applyAnthropicAccess(model, conditions)
	case "antigravity":
		r.antigravityPatch(&patch)
	case "kimi":
		r.Rules.SignatureMode = "passback"
	case "zhipu":
		r.Rules.SignatureMode = "passback"
		if model == "glm-5.3" {
			r.Rules.ThinkingMode = "glm53"
		}
	case "deepseek":
		r.Rules.SignatureMode = "passback"
	case "minimax":
		r.Rules.SignatureMode = "passback"
	}
	r.applyMessagesEncoding(conditions)
	if len(conditions) > 0 {
		patch.Conditions = &conditions
	}
	if t.Ollama {
		cap := OllamaDefaultOutputLimit
		if t.OllamaOutputCap != nil {
			cap = *t.OllamaOutputCap
		}
		if cap > 0 {
			// A positive provider cap narrows the catalog output limit used by
			// ApplyModelAttributeParameters for clamping. Administrator
			// attribute overrides can replace that limit afterward.
			r.Rules.ClampOutput = true
			patch.OutputLimit = modelcatalog.MinimumLimit(r.Attributes.OutputLimit, &cap)
		}
	}
	r.patch(patch, "platform")
	responsesPlatform := ""
	if t.usesCanonicalIdentity() {
		responsesPlatform = author
		if responsesPlatform == "" {
			responsesPlatform = "unverified"
		}
	}
	if fallback := ResponsesForModel(responsesPlatform, model); fallback != nil {
		mergedResponses, filled := modelcatalog.FillMissingResponses(r.Attributes.Responses, fallback)
		r.Attributes.Responses = mergedResponses
		if len(filled) > 0 {
			if _, exists := r.Sources["responses"]; !exists {
				r.Sources["responses"] = "platform"
			}
			for _, field := range filled {
				r.Sources["responses."+field] = "platform"
			}
		}
	}
	// Fill only unset media fields from registered family defaults so catalog
	// and supplement declarations remain authoritative while unbundled models
	// still obtain baseline media parameters.
	if fallback := MediaForModel(t.servicePlatform(), model); fallback != nil {
		mergedMedia, filled := modelcatalog.FillMissingMedia(r.Attributes.Media, fallback)
		r.Attributes.Media = mergedMedia
		if len(filled) > 0 {
			if _, exists := r.Sources["media"]; !exists {
				r.Sources["media"] = "platform"
			}
			for _, field := range filled {
				r.Sources["media."+field] = "platform"
			}
		}
	}
}

// applyAdapter restricts resolved attributes to the selected converter's
// representations after administrator overrides have been applied. Cross-text
// conversion intersects known modalities with text and image so unsupported
// audio, video, and PDF choices do not remain advertised on converted routes.
//
// Image and video entries impose their output modalities separately from
// ordinary text conversion, and OpenAI OAuth image routes disable input
// fidelity even when configured true. Provider-specific media restrictions run
// alongside these shared protocol constraints, and each constrained attribute
// receives the adapter source label.
func (r *Resolution) applyAdapter() {
	t := r.Target
	patch := modelcatalog.Attributes{}
	if t.ClientProtocol != "" && t.UpstreamProtocol != "" && t.ClientProtocol != t.UpstreamProtocol &&
		(!isOpenAIResponsesProtocol(t.ClientProtocol) || !isOpenAIResponsesProtocol(t.UpstreamProtocol)) &&
		!strings.Contains(t.ClientProtocol, "images_") && !strings.Contains(t.ClientProtocol, "videos_") {
		// Text protocol conversion has a narrower representation than a catalog
		// modality declaration, whereas native Responses HTTP, WebSocket, and Compact
		// routes preserve the same item envelope. Restrict known lists after
		// configuration so unsupported audio, video, and PDF choices disappear on
		// lossy conversions.
		allowed := []string{"text", "image"}
		if r.Attributes.InputModalities != nil {
			patch.InputModalities = modelcatalog.IntersectStrings(r.Attributes.InputModalities, &allowed)
		}
		if r.Attributes.OutputModalities != nil {
			patch.OutputModalities = modelcatalog.IntersectStrings(r.Attributes.OutputModalities, &allowed)
		}
	}
	if strings.Contains(t.ClientProtocol, "images_") && t.Platform == "openai" && (t.ProviderType == "oauth" || t.ProviderType == "setup-token") {
		// The OAuth image path applies its own tool payload. Override
		// configured input fidelity support so PrepareModelAttributeParameters
		// removes the unsupported parameter for this route.
		mediaPatch := &modelcatalog.MediaCapabilities{InputFidelity: new(false)}
		if r.Attributes.Media != nil && len(r.Attributes.Media.InputFidelities) > 0 {
			mediaPatch.InputFidelities = []string{}
		}
		patch.Media = mediaPatch
	}
	if (strings.Contains(t.ClientProtocol, "images_") || t.ClientProtocol == "gemini_generate_content") &&
		(t.Platform == "gemini" || t.Platform == "antigravity" || t.Platform == "grok") &&
		r.Attributes.Media != nil {
		// Native Gemini generateContent and Grok imagine wire requests carry
		// neither mask inpainting fields nor OpenAI-only output_format,
		// compression, or complexity controls. Restrict only conflicting fields
		// so unaffected profiles stay clean.
		var mediaPatch modelcatalog.MediaCapabilities
		restricted := false
		if slices.Contains(r.Attributes.Media.ImageOperations, "inpaint") {
			allowedOps := []string{"generate", "edit"}
			mediaPatch.ImageOperations = *modelcatalog.IntersectStrings(&r.Attributes.Media.ImageOperations, &allowedOps)
			restricted = true
		}
		if len(r.Attributes.Media.OutputFormats) > 0 {
			mediaPatch.OutputFormats = []string{}
			restricted = true
		}
		if r.Attributes.Media.OutputCompression != nil && *r.Attributes.Media.OutputCompression {
			mediaPatch.OutputCompression = new(false)
			restricted = true
		}
		if len(r.Attributes.Media.Complexities) > 0 {
			mediaPatch.Complexities = []string{}
			restricted = true
		}
		if restricted {
			patch.Media = &mediaPatch
		}
	}
	// Media client entries need their own output representation after ordinary
	// text conversion handling. Restrict known image outputs to image and
	// known video outputs to video.
	if strings.Contains(t.ClientProtocol, "images_") {
		if r.Attributes.InputModalities != nil {
			patch.InputModalities = modelcatalog.IntersectStrings(r.Attributes.InputModalities, new([]string{"text", "image"}))
		}
		if r.Attributes.OutputModalities != nil {
			patch.OutputModalities = modelcatalog.IntersectStrings(r.Attributes.OutputModalities, new([]string{"image"}))
		}
	} else if strings.Contains(t.ClientProtocol, "videos_") {
		if r.Attributes.OutputModalities != nil {
			patch.OutputModalities = modelcatalog.IntersectStrings(r.Attributes.OutputModalities, new([]string{"video"}))
		}
	}
	r.patch(patch, "adapter")
}

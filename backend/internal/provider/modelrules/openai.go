package modelrules

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// openai.go defines OpenAI model and authentication rules for Chat, Responses,
// Compact and Images. Author-level sampling and native Responses feature rules
// also apply through canonical and profile model references, while OAuth
// restrictions require the selected OpenAI account route. Native first-party
// Chat selection uses the exact model restriction for ordinary function tools
// on GPT-6.2.

// applyOpenAIEncoding selects payload controls for the final OpenAI author identity.
func (r *Resolution) applyOpenAIEncoding(model string, patch *modelcatalog.Attributes, conditions modelcatalog.ParameterConditions) {
	t := r.Target
	// OpenAI rules describe Chat and Responses payloads. A Messages route has
	// no registered representation for these model controls.
	if t.UpstreamProtocol == "anthropic_messages" {
		return
	}
	switch model {
	case "gpt-3.5-turbo", "gpt-4", "gpt-4-turbo", "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "gpt-4o", "gpt-4o-2024-05-13", "gpt-4o-2024-08-06", "gpt-4o-2024-11-20", "gpt-4o-mini", "gpt-5.1", "gpt-5.1-codex", "gpt-5.1-codex-mini", "gpt-5.1-codex-max", "gpt-5.2", "gpt-5.2-chat-latest", "gpt-5.2-pro", "gpt-5.2-codex":
		// These registered identities declare verbosity unavailable. The
		// OpenAI forwarding transformer reads this flag when removing
		// text.verbosity from their request bodies.
		r.Rules.Verbosity = new(false)
	}
	if (t.ServiceID() == "openai" || t.usesCanonicalIdentity()) && r.Attributes.Temperature != nil && !*r.Attributes.Temperature {
		// OpenAI model metadata with unavailable temperature also restricts
		// top_p. Both author routes and qualified intermediary identities
		// therefore remove the same sampling fields from their requests.
		patch.TopP = new(false)
	}
	if (t.ServiceID() == "openai" || t.usesCanonicalIdentity()) && slices.Contains([]string{"gpt-5.2", "gpt-5.4"}, model) {
		// These registered sampling controls depend on none effort. Keep
		// their request condition so ForRequest evaluates the same model
		// with each supplied reasoning state.
		conditions["temperature"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
		conditions["top_p"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
		patch.TopP = new(true)
	}
	if model == "gpt-6.3-astra" && (t.UpstreamProtocol == "" || isOpenAIResponsesProtocol(t.UpstreamProtocol)) && r.Attributes.InputModalities == nil {
		// Seed baseline GPT-6.3 Astra input modalities when catalog metadata is
		// absent so standalone views retain inline audio support on native Responses.
		patch.InputModalities = new([]string{"text", "image", "audio", "pdf"})
	}
	if t.UpstreamProtocol == "openai_chat_completions" && (t.ServiceID() == "openai" || t.usesCanonicalIdentity()) {
		// Tool capability can differ between Chat and Responses for one
		// model. Apply the registered Chat restriction here so route
		// attributes retain that protocol distinction.
		switch model {
		case "gpt-6-astra", "gpt-6.1-sol":
			patch.ToolCall = new(false)
		case "gpt-6-sol", "gpt-6-luna":
			conditions["tool_call"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
		}
	}
}

// OpenAIChatFunctionToolsUnsupported identifies models whose first-party Chat
// endpoint cannot accept ordinary function tools. Callers resolve the outgoing
// model and confirm the first-party endpoint before applying the restriction.
func OpenAIChatFunctionToolsUnsupported(model string) bool {
	switch normalize(model) {
	case "gpt-6.2-astra", "gpt-6.2-sol":
		return true
	default:
		return false
	}
}

// applyOpenAIAccess applies OAuth and Compact restrictions for the selected account route.
func (r *Resolution) applyOpenAIAccess(model string, patch *modelcatalog.Attributes) {
	t := r.Target
	if t.ProviderType == "oauth" || t.ProviderType == "setup-token" {
		// OAuth route encoders use their own output and sampling controls.
		// Mark unsupported attributes and dropped fields so forwarding
		// uses the selected authentication variant.
		patch.Temperature, patch.TopP = new(false), new(false)
		r.Rules.OutputParameter = new(false)
		r.Rules.DropFields = []string{"max_output_tokens", "max_completion_tokens", "frequency_penalty", "presence_penalty"}
		if model == "gpt-5.3-codex-spark" {
			patch.InputModalities = new([]string{"text"})
			patch.Attachment = new(false)
			r.Rules.ImageGenerationTool = new(false)
		}
		if t.Endpoint == "compact" && slices.Contains([]string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"}, model) {
			// These registered Compact routes encode max effort as xhigh.
			// Remove max from display choices and retain its request
			// rewrite in EffortAliases.
			if r.Attributes.ReasoningOptions != nil {
				patch.ReasoningOptions = new(removeEffort(r.Attributes.ReasoningOptions, "max"))
			}
			r.Rules.EffortAliases = map[string]string{"max": "xhigh"}
		}
	}
}

// removeEffort copies the control list while omitting one effort string from
// effort options. Nil inputs produce an empty list; retained pointer values
// and budget endpoints remain shared until attribute merging clones them.
func removeEffort(options *[]modelcatalog.ReasoningOption, effort string) []modelcatalog.ReasoningOption {
	result := []modelcatalog.ReasoningOption{}
	if options == nil {
		return result
	}
	for _, option := range *options {
		if option.Type == "effort" {
			option.Values = slices.DeleteFunc(slices.Clone(option.Values), func(value *string) bool { return value != nil && *value == effort })
		}
		result = append(result, option)
	}
	return result
}

// ResponsesForModel returns fallback native Responses capabilities for
// registered OpenAI models when catalog or supplement data omits those fields.
func ResponsesForModel(platform, model string) *modelcatalog.ResponsesCapabilities {
	if platform != "" && platform != "openai" {
		return nil
	}
	switch strings.TrimPrefix(normalize(model), "openai/") {
	case "gpt-6.3-astra":
		return &modelcatalog.ResponsesCapabilities{
			PersistentReasoning: new(true),
			HostedClock:         new(true),
			VideoRead:           new(true),
		}
	default:
		return nil
	}
}

// openaiMedia returns fallback media parameters for registered OpenAI image
// models when catalog or supplement data omits those fields.
func openaiMedia(model string) *modelcatalog.MediaCapabilities {
	switch {
	case model == "dall-e-2":
		return &modelcatalog.MediaCapabilities{
			ImageOperations:    []string{"generate", "edit", "inpaint"},
			ImageSizeMode:      new(modelcatalog.ImageSizeModePixelPresets),
			ImageSizes:         []string{"256x256", "512x512", "1024x1024"},
			Complexities:       []string{},
			OutputFormats:      []string{},
			OutputCompression:  new(false),
			MaxReferenceImages: new(1),
			InputFidelity:      new(false),
			InputFidelities:    []string{},
		}
	case model == "dall-e-3":
		return &modelcatalog.MediaCapabilities{
			ImageOperations:    []string{"generate"},
			ImageSizeMode:      new(modelcatalog.ImageSizeModePixelPresets),
			ImageSizes:         []string{"1024x1024", "1792x1024", "1024x1792"},
			Qualities:          []string{"standard", "hd"},
			Complexities:       []string{},
			Styles:             []string{"vivid", "natural"},
			OutputFormats:      []string{},
			OutputCompression:  new(false),
			MaxReferenceImages: new(0),
			InputFidelity:      new(false),
			InputFidelities:    []string{},
		}
	case slices.Contains([]string{"gpt-image-1", "gpt-image-1-mini", "gpt-image-1.5", "chatgpt-image-latest"}, model):
		return &modelcatalog.MediaCapabilities{
			ImageOperations:    []string{"generate", "edit", "inpaint"},
			ImageSizeMode:      new(modelcatalog.ImageSizeModePixelPresets),
			ImageSizes:         []string{"auto", "1024x1024", "1536x1024", "1024x1536"},
			Qualities:          []string{"auto", "low", "medium", "high"},
			Complexities:       []string{},
			BackgroundOptions:  []string{"auto", "transparent", "opaque"},
			OutputFormats:      []string{"png", "jpeg", "webp"},
			OutputCompression:  new(true),
			MaxReferenceImages: new(16),
			InputFidelity:      new(true),
			InputFidelities:    []string{"low", "high"},
		}
	case strings.HasPrefix(model, "gpt-image-2"):
		// GPT Image 2 family accepts arbitrary 16-pixel dimension multiples up to
		// 4K pixel area, while its false input_fidelity flag removes that field
		// from Responses image tools.
		result := &modelcatalog.MediaCapabilities{
			ImageOperations: []string{"generate", "edit", "inpaint"},
			ImageSizeMode:   new(modelcatalog.ImageSizeModeCustomDimensions),
			ImageSizes: []string{
				"auto", "1024x1024", "1536x1024", "1024x1536",
				"2048x2048", "2048x1152", "1152x2048", "3840x2160", "2160x3840",
			},
			CustomSize: &modelcatalog.CustomImageSizeCapabilities{
				AllowAuto:      new(true),
				Step:           16,
				MinWidth:       480,
				MaxWidth:       3840,
				MinHeight:      480,
				MaxHeight:      3840,
				MinPixels:      655360,
				MaxPixels:      8294400,
				MaxAspectRatio: 3,
			},
			Qualities:          []string{"auto", "low", "medium", "high"},
			Complexities:       []string{},
			BackgroundOptions:  []string{"auto", "transparent", "opaque"},
			OutputFormats:      []string{"png", "jpeg", "webp"},
			OutputCompression:  new(true),
			MaxReferenceImages: new(16),
			InputFidelity:      new(false),
			InputFidelities:    []string{},
		}
		if strings.HasPrefix(model, "gpt-image-2.6") {
			result.Qualities = []string{"auto", "low", "medium", "high", "xhigh", "max"}
			result.Complexities = []string{"low", "medium", "high"}
			result.OutputFormats = []string{"png", "jpeg", "webp", "gif"}
		}
		return result
	default:
		return nil
	}
}

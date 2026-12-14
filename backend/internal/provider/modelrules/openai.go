package modelrules

import (
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// openai.go defines OpenAI model and authentication rules for Chat, Responses,
// Compact and Images. Author-level sampling and native Responses feature rules
// also apply through canonical and profile model references, while OAuth
// restrictions require the selected OpenAI account route. Native first-party
// Chat function tools depend on effective effort and verified model identity.

// gptGeneration reads the numeric generation of an already verified OpenAI
// model. Never use the result for catalog lookup, pricing, or name rewriting.
func gptGeneration(model string) (int, int) {
	id, ok := strings.CutPrefix(model, "gpt-")
	if !ok || strings.Contains(id, "/") {
		return 0, 0
	}
	version, _, _ := strings.Cut(id, "-")
	major, minor, dotted := strings.Cut(version, ".")
	ma, err := strconv.Atoi(major)
	if err != nil {
		return 0, 0
	}
	if !dotted {
		return ma, 0
	}
	mi, err := strconv.Atoi(minor)
	if err != nil {
		return 0, 0
	}
	return ma, mi
}

// applyOpenAIEncoding selects payload controls for the final OpenAI author identity.
func (r *Resolution) applyOpenAIEncoding(model string, hasReference bool, patch *modelcatalog.Attributes, conditions modelcatalog.ParameterConditions) {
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
	authorVerified := t.ServiceID() == "openai" || t.usesCanonicalIdentity() || hasReference
	if authorVerified && r.Attributes.Temperature != nil && !*r.Attributes.Temperature && r.Attributes.TopP == nil {
		// OpenAI model metadata lacking an explicit top_p declaration disables top_p
		// alongside unavailable temperature so author routes and references drop both.
		patch.TopP = new(false)
	}
	if authorVerified && slices.Contains([]string{"gpt-5.2", "gpt-5.4"}, model) {
		// These registered sampling controls depend on none effort. Keep
		// their request condition so ForRequest evaluates the same model
		// with each supplied reasoning state.
		conditions["temperature"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
		conditions["top_p"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
		if r.Attributes.TopP == nil {
			patch.TopP = new(true)
		}
	}
	if model == "gpt-6.3-astra" && (t.UpstreamProtocol == "" || isOpenAIResponsesProtocol(t.UpstreamProtocol)) && r.Attributes.InputModalities == nil {
		// Seed baseline GPT-6.3 Astra input modalities when catalog metadata is
		// absent so standalone views retain inline audio support on native Responses.
		patch.InputModalities = new([]string{"text", "image", "audio", "pdf"})
	}
	if t.UpstreamProtocol != "openai_chat_completions" || !authorVerified {
		return
	}
	// Author declarations apply to identified service routes and explicit
	// references. An opaque relay never inherits a rule just by model spelling.
	major, minor := gptGeneration(model)
	if major < 5 || major == 5 && minor < 4 {
		return
	}
	// Explicitly documented exclusions also work in a detached rule view.
	switch model {
	case "gpt-6.1-terra", "gpt-6-astra", "gpt-6.1-sol", "gpt-6.2-astra", "gpt-6.2-sol":
		patch.ToolCall = new(false)
		return
	}
	if r.CanonicalAuthor != "openai" && !t.usesCanonicalIdentity() && r.Attributes.ReasoningOptions == nil {
		return
	}
	if none := r.Attributes.EffortSupport("none"); none != nil && !*none {
		patch.ToolCall = new(false)
		return
	}
	conditions["tool_call"] = modelcatalog.ParameterCondition{Efforts: []string{"none"}}
	if major == 5 && minor == 4 && r.Attributes.DefaultReasoningEffort == nil {
		patch.DefaultReasoningEffort = new("none")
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

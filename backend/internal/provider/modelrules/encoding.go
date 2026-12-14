package modelrules

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// encoding.go selects model payload constraints from a model's author identity
// and the request protocol. An OpenCode offering can use a different outbound
// name from its canonical model, so its retained AttributeModel supplies the
// author and model used here. Missing or unrecognized author qualification
// leaves those model rules unavailable. Native services retain their existing
// service recognition and complete model normalization.
//
// Sampling conditions, thinking representations, and prohibited request fields
// accompany the model across supported protocols. Authentication restrictions,
// service output limits, site-specific behavior, and media policies remain in
// platform.go. Request-state defaults use the same identity as the encoding
// rules so an alias with omitted thinking controls behaves like its author
// model. The original Target continues to identify the service and outbound name.

// applyModelEncoding adds model payload rules before service and administrator
// patches. OpenCode requires a qualified canonical author and a supported text
// protocol; other routes retain their native service or explicit profile
// reference rules, including metadata queries whose protocol is unselected.
//
// Conditions describe display capabilities until ForRequest evaluates a request.
// This method keeps authentication and endpoint policies outside the model rule
// selection, so a canonical OpenAI identity cannot acquire Codex OAuth field
// removal or Compact effort aliases through an intermediary.
func (r *Resolution) applyModelEncoding(author, model string, hasReference bool, patch *modelcatalog.Attributes, conditions modelcatalog.ParameterConditions) {
	t := r.Target
	// Intermediary encodings are selected explicitly; model constraints cannot be
	// inferred for a different wire shape or a route with no selected protocol.
	if t.usesCanonicalIdentity() && !slices.Contains([]string{"openai_chat_completions", "openai_responses", "anthropic_messages"}, t.UpstreamProtocol) {
		return
	}
	switch author {
	case "openai":
		r.applyOpenAIEncoding(model, hasReference, patch, conditions)
	case "grok":
		r.applyGrokEncoding(model, patch)
	case "deepseek":
		r.applyDeepSeekEncoding(model, hasReference, patch, conditions)
	}
}

// applyMessagesEncoding adds signatures and thinking representations after the
// service-specific rules. OpenCode requires the declared canonical author to
// own the signature family, and other platforms retain their Messages model
// recognition for compatible services and hosted variants. The model name
// remains the canonical name throughout these checks, so an intermediary alias
// cannot lose the author model's adaptive mode. Service rules run first because
// compatible Messages encoding may refine their default thinking representation.
func (r *Resolution) applyMessagesEncoding(author, model string, conditions modelcatalog.ParameterConditions) {
	t := r.Target
	if t.UpstreamProtocol != "anthropic_messages" {
		return
	}
	signature := thinkingSignatureMode(model)
	if t.usesCanonicalIdentity() {
		switch author {
		case "anthropic":
			if signature != "anthropic" {
				return
			}
		case "deepseek", "kimi", "zhipu", "minimax", "alibaba":
			if signature != "passback" {
				return
			}
		default:
			return
		}
	}
	// Claude sampling and adaptive thinking belong to its Messages encoding;
	// intermediaries carrying that model need the same payload constraints as author endpoints.
	if strings.HasPrefix(canonicalClaudeModelName(model), "claude-") {
		conditions["temperature"] = modelcatalog.ParameterCondition{Thinking: new(false)}
		r.Rules.ThinkingMode = claudeThinkingMode(model, r.Attributes)
	}
	if signature != "" {
		r.Rules.SignatureMode = signature
	}
	// MiniMax Messages uses adaptive thinking and GLM 5.3 uses glm53 thinking
	// even when served or referenced through non-native relay aliases.
	if strings.HasPrefix(model, "minimax-m") {
		r.Rules.ThinkingMode = "adaptive"
	} else if model == "glm-5.3" {
		r.Rules.ThinkingMode = "glm53"
	}
}

// encodingIdentity returns the author family and normalized model name used for
// payload rules and request defaults. Targets whose rules come from OpenCode
// canonical references require a qualified AttributeModel; unknown authors and
// missing qualifications return empty values.
//
// Native routes retain service-based selection, Google resource normalization,
// and service-prefix removal. On unidentified custom relays, explicit
// "<author>/<model>" qualification or a profile reference's verified catalog
// author selects the author's model rules without altering Target.Platform,
// catalog service identity, or the outbound Model.
func (t Target) encodingIdentity(canonicalAuthor string, hasReference bool) (string, string) {
	model := normalize(t.Model)
	if t.usesCanonicalIdentity() {
		// A qualified reference supplies author evidence independently of the
		// service alias. Reject incomplete and nested references before choosing rules.
		author, name, qualified := strings.Cut(normalize(t.AttributeModel), "/")
		family := serviceRuleFamily(author)
		if !qualified || name == "" || strings.Contains(name, "/") || family == "" {
			return "", ""
		}
		return family, name
	}
	if t.Platform == "gemini" || t.Platform == "antigravity" ||
		(t.Platform == "openai" && t.ServiceID() == "") {
		model = googleResourceModel(model)
	}
	if t.ServiceID() != "" {
		model = strings.TrimPrefix(model, t.ServiceID()+"/")
		return t.servicePlatform(), model
	}
	if prefix, bare, qualified := strings.Cut(model, "/"); qualified && bare != "" && !strings.Contains(bare, "/") {
		if family := serviceRuleFamily(prefix); family != "" {
			return family, bare
		}
	}
	if hasReference && canonicalAuthor != "" {
		if family := serviceRuleFamily(canonicalAuthor); family != "" {
			return family, model
		}
	}
	return t.servicePlatform(), model
}

// thinkingSignatureMode selects signature handling for registered Messages
// model families. Passback families retain their thinking payloads, Claude
// names use Anthropic signatures, and unrecognized identities return no
// protocol-specific choice.
func thinkingSignatureMode(model string) string {
	canonicalClaude := canonicalClaudeModelName(model)
	switch {
	case strings.HasPrefix(model, "deepseek-"), strings.HasPrefix(model, "kimi-"), strings.HasPrefix(model, "moonshot-"), strings.HasPrefix(model, "glm-"), model == "k3", model == "k3-256k", strings.HasPrefix(model, "minimax-m"):
		return "passback"
	case strings.Contains(model, "-thinking") && (strings.HasPrefix(model, "qwen-") || strings.HasPrefix(model, "qwen2-") || strings.HasPrefix(model, "qwen3-") || strings.HasPrefix(model, "qwen4-")):
		return "passback"
	case strings.HasPrefix(canonicalClaude, "claude-"), strings.HasPrefix(model, "opus-"), strings.HasPrefix(model, "sonnet-"), strings.HasPrefix(model, "haiku-"):
		return "anthropic"
	default:
		return ""
	}
}

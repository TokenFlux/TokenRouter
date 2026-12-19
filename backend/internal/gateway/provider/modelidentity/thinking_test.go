package modelidentity

import (
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// TestResolveThinkingProtocol resolves strict, passback, and unknown families
// through the catalogue's Anthropic-message rules. Complete family matches
// select their policy while embedded names and empty inputs remain unknown.
func TestResolveThinkingProtocol(t *testing.T) {
	tests := []struct {
		name  string           // named protocol scenario
		model string           // catalogue model input
		want  ThinkingProtocol // expected signature policy
	}{
		{name: "claude strict", model: "claude-sonnet-4-5", want: ThinkingProtocolAnthropicStrict},
		{name: "opus strict", model: "opus-4-5", want: ThinkingProtocolAnthropicStrict},
		{name: "deepseek passback", model: "deepseek-v4-pro", want: ThinkingProtocolPassbackRequired},
		{name: "kimi passback", model: "kimi-k2.6", want: ThinkingProtocolPassbackRequired},
		{name: "kimi k3 passback", model: "kimi-k3", want: ThinkingProtocolPassbackRequired},
		{name: "kimi code k3 passback", model: "k3", want: ThinkingProtocolPassbackRequired},
		{name: "kimi code k3 256k passback", model: "k3-256k", want: ThinkingProtocolPassbackRequired},
		{name: "moonshot passback", model: "moonshot-v1-32k", want: ThinkingProtocolPassbackRequired},
		{name: "glm passback", model: "glm-5.1", want: ThinkingProtocolPassbackRequired},
		{name: "minimax passback", model: "MiniMax-M2.7-highspeed", want: ThinkingProtocolPassbackRequired},
		{name: "qwen thinking passback", model: "qwen3-235b-a22b-thinking-2507", want: ThinkingProtocolPassbackRequired},
		{name: "qwen non thinking unknown", model: "qwen3-32b", want: ThinkingProtocolUnknown},
		{name: "embedded k3 unknown", model: "foo-k3-bar", want: ThinkingProtocolUnknown},
		{name: "gpt unknown", model: "gpt-5.5", want: ThinkingProtocolUnknown},
		{name: "empty unknown", model: "", want: ThinkingProtocolUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveThinkingProtocol(tt.model); got != tt.want {
				t.Fatalf("ResolveThinkingProtocol(%q) = %v, want %v", tt.model, got, tt.want)
			}
		})
	}
}

// TestThinkingProtocolForResolutionHonorsReferenceModels resolves custom relay
// aliases whose resolved execution rules or attribute models point to strict
// Anthropic or passback-required families. Signature guards must follow the
// referenced family rather than treating the opaque relay alias as unknown.
func TestThinkingProtocolForResolutionHonorsReferenceModels(t *testing.T) {
	claudeRef := &modelrules.Resolution{
		Target: modelrules.Target{Model: "relay-claude", AttributeModel: "anthropic/claude-opus-4-7"},
		Rules:  modelrules.ExecutionRules{SignatureMode: "anthropic"},
	}
	if got := ThinkingProtocolForResolution(claudeRef, "relay-claude"); got != ThinkingProtocolAnthropicStrict {
		t.Fatalf("ThinkingProtocolForResolution(claudeRef) = %v, want %v", got, ThinkingProtocolAnthropicStrict)
	}
	if !ShouldRectifyThinkingSignatureErrorForResolution(claudeRef, "relay-claude") {
		t.Fatal("strict reference resolution should allow signature rectification retry")
	}
	if !ShouldApplyRetryFiltersForResolution(claudeRef, "relay-claude") {
		t.Fatal("strict reference resolution should allow retry filters")
	}
	if got := EffectiveThinkingModel(claudeRef, "relay-claude"); got != "claude-opus-4-7" {
		t.Fatalf("EffectiveThinkingModel(claudeRef) = %q, want claude-opus-4-7", got)
	}

	passbackRef := &modelrules.Resolution{
		Target: modelrules.Target{Model: "relay-ds", AttributeModel: "deepseek/deepseek-v4-pro"},
		Rules:  modelrules.ExecutionRules{SignatureMode: "passback"},
	}
	if got := ThinkingProtocolForResolution(passbackRef, "relay-ds"); got != ThinkingProtocolPassbackRequired {
		t.Fatalf("ThinkingProtocolForResolution(passbackRef) = %v, want %v", got, ThinkingProtocolPassbackRequired)
	}
	if ShouldRectifyThinkingSignatureErrorForResolution(passbackRef, "relay-ds") {
		t.Fatal("passback reference resolution must not rectify thinking signatures")
	}
}

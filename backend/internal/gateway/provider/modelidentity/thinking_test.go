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

// TestThinkingProtocolGuards compares strict Anthropic prefiltering with
// passback and unknown model families. Strict prefiltering activates, passback
// prefiltering and signature repair stay disabled, and unknown-model retry
// filtering stays disabled.
func TestThinkingProtocolGuards(t *testing.T) {
	if !ShouldPreFilterThinkingBlocks("claude-sonnet-4-5") {
		t.Fatal("Anthropic strict 模型应执行预过滤")
	}
	if ShouldPreFilterThinkingBlocks("deepseek-v4-pro") {
		t.Fatal("passback-required 上游不应执行预过滤")
	}
	if ShouldRectifyThinkingSignatureError("kimi-k2.6") {
		t.Fatal("passback-required 上游不应执行签名整流 retry")
	}
	if ShouldApplyRetryFilters("gpt-5.5") {
		t.Fatal("unknown 上游不应执行 retry 变形")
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
	if !ShouldPreFilterThinkingBlocksForResolution(claudeRef, "relay-claude") {
		t.Fatal("strict reference resolution should pre-filter unsigned thinking blocks")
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
	if ShouldPreFilterThinkingBlocksForResolution(passbackRef, "relay-ds") {
		t.Fatal("passback reference resolution must not pre-filter thinking blocks")
	}
	if ShouldRectifyThinkingSignatureErrorForResolution(passbackRef, "relay-ds") {
		t.Fatal("passback reference resolution must not rectify thinking signatures")
	}
}

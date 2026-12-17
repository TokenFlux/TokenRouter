package openai

import (
	"strings"
	"testing"
)

// TestCodexBaseInstructionsForModel checks legacy names and provider-qualified
// aliases. Each lookup must preserve the entire embedded text, including
// whitespace, even when multiple prompts start with the same sentence.
func TestCodexBaseInstructionsForModel(t *testing.T) {
	cases := []struct {
		model string // requested model name
		want  string // untrimmed embedded template
	}{
		{"gpt-5-codex", DefaultInstructions},
		{"gpt-5.3-codex", DefaultInstructions},
		{"gpt-5.3-codex-spark", DefaultInstructions},
		{"gpt-5.1-codex-max", DefaultInstructions},
		{"openai/gpt-5.2-codex", DefaultInstructions},
		{"codex-auto-review", DefaultInstructions},
		{" GPT-5.5 ", instructionsGPT55},
		{"openai/gpt-5.2", instructionsGPT52},
		{"codex-relay/openai/GPT-5.2-pro", instructionsGPT52},
		{"openai/gpt-5.1", instructionsGPT51},
		{"gpt-5.10", instructionsGPT55},
		{"gpt-5.20", instructionsGPT55},
		{"gpt-5.6", instructionsGPT55},
		{"gpt-5.6-sol-preview", instructionsGPT55},
		{"gpt-5", instructionsGPT55},
		{"gpt-5.4", instructionsGPT55},
		{"gpt-5.3", instructionsGPT55},
		{"some-unknown-model", instructionsGPT55},
		{"", instructionsGPT55},
	}
	for _, c := range cases {
		got := CodexBaseInstructionsForModel(c.model)
		if got != c.want || strings.TrimSpace(got) == "" {
			t.Errorf("model %q: expected the complete nonblank template", c.model)
		}
	}
}

// TestCodexOAuthModelInstructions exercises the OAuth transform with pinned
// releases and aliases. Unknown versions use the fallback, and explicit caller
// instructions survive model-specific synthesis unchanged.
func TestCodexOAuthModelInstructions(t *testing.T) {
	cases := []struct {
		model string // model name sent upstream
		want  string // expected instruction text
	}{
		{"gpt-5.6-sol", instructionsGPT56},
		{"gpt-5.6-terra", instructionsGPT56},
		{"gpt-5.6-luna", instructionsGPT56},
		{"openai/gpt-5.6-luna-openai-compact", instructionsGPT56},
		{"gpt-6", instructionsGPT6Astra},
		{"gpt-6-astra", instructionsGPT6Astra},
		{"gpt-6.2-astra", instructionsGPT62Astra},
		{"gpt-6.3-astra", instructionsGPT63Astra},
		{"openai/gpt-6.3-astra-high", instructionsGPT63Astra},
		{"openai/gpt-6.3-astra-2026-12-11-max-openai-compact", instructionsGPT63Astra},
		{" OpenAI/GPT-6-ASTRA-2026-09-01 ", instructionsGPT6Astra},
		{"gpt-6.1-sol", instructionsGPT61Sol},
		{"gpt-6.2-sol", instructionsGPT62Sol},
		{"openai/gpt-6.2-sol-2026-11-17", instructionsGPT62Sol},
		{"openai/gpt-6.1-sol-high", instructionsGPT61Sol},
		{"openai/gpt-6.1_sol-openai-compact", instructionsGPT61Sol},
		{"gpt-6-astral", instructionsGPT55},
		{"gpt-6-sol", instructionsGPT6Sol},
		{"gpt-6-luna", instructionsGPT6Luna},
		{" OpenAI/GPT_6--LUNA low ", instructionsGPT6Luna},
		{"gpt-6.1-terra", instructionsGPT61Terra},
		{"gpt-6.1-terra-2026-10-26", instructionsGPT61Terra},
		{"gpt-6.3-terra", instructionsGPT55},
		{"gpt-6.4-astra", instructionsGPT55},
		{"gpt-6.12-sol", instructionsGPT55},
		{"gpt-6.3-astra-preview", instructionsGPT55},
		{"gpt-6.2-sol-2026-02-30", instructionsGPT55},
		{" OpenAI/GPT-6.1-TERRA-HIGH ", instructionsGPT61Terra},
		{"gpt-6.1-terra-minimal", instructionsGPT61Terra},
		{"gpt-6.1-terra-openai-compact", instructionsGPT61Terra},
		{"gpt-6.1-terra-preview", instructionsGPT55},
		{"gpt-6.1-sol-preview", instructionsGPT55},
		{"gpt-6.8-luna", instructionsGPT55},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			body := map[string]any{"model": tc.model, "input": "hello"}
			result := ApplyCodexOAuthTransformWithOptions(body, CodexOAuthTransformOptions{})
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			if got := body["instructions"]; got != strings.TrimSpace(tc.want) || got == "" {
				t.Fatal("OAuth transform did not insert the expected model instructions")
			}

			body["instructions"] = " Client instructions. "
			result = ApplyCodexOAuthTransformWithOptions(body, CodexOAuthTransformOptions{})
			if result.Error != nil {
				t.Fatal(result.Error)
			}
			if got := body["instructions"]; got != " Client instructions. " {
				t.Fatal("OAuth transform changed explicit instructions")
			}
		})
	}
}

// TestIsOpenAICodexModelIncludesGPT6MinorVariants covers passthrough separately
// from prompt availability. New minor releases still reject blank instructions,
// while unrelated model names and provider prefixes alone do not opt in.
func TestIsOpenAICodexModelIncludesGPT6MinorVariants(t *testing.T) {
	for _, model := range []string{
		"openai/gpt-5.6-sol",
		"gpt-5.6-terra",
		"gpt-5.6-luna",
		"gpt-6",
		"gpt-6-astra",
		"gpt-6-luna",
		"gpt-6-sol-high",
		"gpt-6-terra",
		"gpt-6.1-sol",
		"gpt-6.2-astra",
		"gpt-6.2-sol",
		"gpt-6.3-astra",
		"gpt-6.3-terra",
		"gpt-6.8-luna",
	} {
		if !IsOpenAICodexModel(model) {
			t.Fatalf("expected IsOpenAICodexModel(%q) to be true", model)
		}
		reason := DetectOpenAIPassthroughInstructionsRejectReason(model, []byte(`{"instructions":" "}`))
		if reason != "instructions_empty" {
			t.Fatalf("model %q: expected blank instruction rejection, got %q", model, reason)
		}
	}
	for _, model := range []string{
		"gpt-60", "gpt-6.", "gpt-6.x-astra", "gpt-6-astral",
		"gpt-4o", "codex-relay/gpt-5.2", "gpt-5.6",
	} {
		if IsOpenAICodexModel(model) {
			t.Fatalf("expected IsOpenAICodexModel(%q) to be false", model)
		}
	}
}

// TestCatalogInstructions distinguishes a pinned template from the legacy
// upstream fallback and ignores unregistered models with a Codex-like name.
func TestCatalogInstructions(t *testing.T) {
	for _, model := range []string{"gpt-5.5", "gpt-6.3-astra", "openai/gpt-5.1-codex-max", "gpt-5.2-pro"} {
		if got := CatalogInstructions(model); got == "" || got != CodexBaseInstructionsForModel(model) {
			t.Errorf("missing known template for %q", model)
		}
	}
	for _, model := range []string{"gpt-6.9-astra", "codex-future", "other-codex", "unknown"} {
		if CatalogInstructions(model) != "" {
			t.Errorf("unexpected template for %q", model)
		}
	}
}

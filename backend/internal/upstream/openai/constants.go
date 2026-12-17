package openai

import (
	_ "embed"
	"regexp"
	"strings"
	"time"
)

// constants.go selects Codex instructions for forwarded requests and provider
// probes. A provider mapping or Compact override can change the outgoing model.
// Callers supply the final identity so the gateway can choose the matching
// prompt without rewriting the model used for routing, pricing, or logging.
//
// OAuth passthrough also needs to know when to validate or supply instructions.
// A new GPT-6 minor release can require that check before a dedicated template
// ships. The lookup therefore reports the requirement independently of prompt
// availability. Only explicitly registered versions share text, even when two
// releases use the same variant name.

// CodexUsageProbeModel is specific to OAuth quota discovery. Connection tests
// receive an explicit model and do not apply provider mappings here.
const CodexUsageProbeModel = "codex-auto-review"

// These prompts come from openai/codex rust-v0.177.4. The first three files
// store codex-rs/core/gpt_{5_codex,5_1,5_2}_prompt.md. The remaining files
// store model_messages.instructions_template from codex-rs/models-manager/models.json.
// Keep separate bindings for the two GPT-6.2 models even when their text agrees.
var (
	// DefaultInstructions contains the GPT-5-Codex base prompt.
	//
	//go:embed instructions.txt
	DefaultInstructions string

	//go:embed instructions_gpt5_1.txt
	instructionsGPT51 string

	//go:embed instructions_gpt5_2.txt
	instructionsGPT52 string

	//go:embed instructions_gpt5_5.txt
	instructionsGPT55 string

	//go:embed instructions_gpt5_6.txt
	instructionsGPT56 string

	//go:embed instructions_gpt6_astra.txt
	instructionsGPT6Astra string

	//go:embed instructions_gpt6_sol.txt
	instructionsGPT6Sol string

	//go:embed instructions_gpt6_luna.txt
	instructionsGPT6Luna string

	//go:embed instructions_gpt6_1_sol.txt
	instructionsGPT61Sol string

	//go:embed instructions_gpt6_1_terra.txt
	instructionsGPT61Terra string

	//go:embed instructions_gpt6_2_astra.txt
	instructionsGPT62Astra string

	//go:embed instructions_gpt6_2_sol.txt
	instructionsGPT62Sol string

	//go:embed instructions_gpt6_3_astra.txt
	instructionsGPT63Astra string

	// gpt6MinorModel keeps passthrough validation active for numeric releases
	// even when the catalog has no entry for their variant.
	gpt6MinorModel = regexp.MustCompile(`^gpt-6\.[0-9]+(-.+)?$`)
)

// CodexBaseInstructionsForModel returns the embedded prompt for the final
// upstream model, preserving the authored whitespace. Unknown names and blank
// templates use GPT-5.5, with the base Codex prompt as the last fallback.
//
// @project-doc docs/interfaces/openai_upstream.md#codex_instructions
func CodexBaseInstructionsForModel(model string) string {
	prompt, _ := lookupCodexInstructions(model)
	if strings.TrimSpace(prompt) != "" {
		return prompt
	}

	// A missing template must still produce usable guidance for requests
	// whose clients rely on the gateway to supply instructions.
	if strings.TrimSpace(instructionsGPT55) != "" {
		return instructionsGPT55
	}
	return DefaultInstructions
}

// CatalogInstructions returns only a known model's published template.
// Discovery must not assign the upstream compatibility fallback to unrelated models.
func CatalogInstructions(model string) string {
	name := codexPromptModelID(model)
	// Upstream compatibility intentionally recognizes arbitrary codex-like
	// names. Only concrete published families receive those instructions here.
	switch name {
	case "gpt-5.5":
		return instructionsGPT55
	case "codex-auto-review", "gpt-5-codex", "gpt-5.1-codex", "gpt-5.1-codex-mini", "gpt-5.2-codex", "gpt-5.3-codex", "gpt-5.3-codex-spark":
		return DefaultInstructions
	}
	if strings.Contains(name, "codex") {
		return ""
	}
	prompt, _ := lookupCodexInstructions(model)
	return prompt
}

// lookupCodexInstructions returns the model's template and whether OAuth
// passthrough applies the Codex instruction rule. Callers that only validate
// the field need the second result even when the template is empty.
//
// Exact release names take precedence over family defaults. Numeric GPT-6
// minor versions without a registered template retain passthrough validation.
// Legacy GPT-5 variants can select a prompt for managed requests without
// imposing that validation on passthrough clients.
func lookupCodexInstructions(model string) (prompt string, required bool) {
	name := codexPromptModelID(model)
	switch name {
	case "gpt-6.3-astra":
		return instructionsGPT63Astra, true
	case "gpt-6.2-astra":
		return instructionsGPT62Astra, true
	case "gpt-6.2-sol":
		return instructionsGPT62Sol, true
	case "gpt-6.1-sol":
		return instructionsGPT61Sol, true
	case "gpt-6.1-terra":
		return instructionsGPT61Terra, true
	case "gpt-6", "gpt-6-astra":
		return instructionsGPT6Astra, true
	case "gpt-6-sol":
		return instructionsGPT6Sol, true
	case "gpt-6-luna":
		return instructionsGPT6Luna, true
	case "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna":
		return instructionsGPT56, true
	}

	// Keep the instruction requirement for recognized but unpinned GPT-6
	// names without assigning another release's variant-specific prompt.
	if gpt6MinorModel.MatchString(name) || name == "gpt-6-terra" || strings.HasPrefix(name, "gpt-6-astra-") {
		return "", true
	}
	// Codex variants such as gpt-5.2-codex use the base coding prompt even
	// when their version also has a general-purpose template.
	if strings.Contains(name, "codex") {
		return DefaultInstructions, true
	}

	switch {
	case name == "gpt-5.2", strings.HasPrefix(name, "gpt-5.2-"):
		return instructionsGPT52, false
	case name == "gpt-5.1", strings.HasPrefix(name, "gpt-5.1-"):
		return instructionsGPT51, false
	default:
		return "", false
	}
}

// codexPromptModelID normalizes the last path segment for prompt lookup.
// A snapshot can carry a local effort and a Compact suffix. Remove these
// from the outside in, leaving unknown qualifiers attached to the model.
func codexPromptModelID(model string) string {
	// A provider prefix can itself contain "codex". Only the model segment
	// identifies the prompt, regardless of the spelling of the provider.
	name := strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
	name = strings.ReplaceAll(name, "_", "-")
	name = strings.Join(strings.Fields(name), "-")
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}

	// Strip local aliases only for prompt selection. The complete outgoing
	// model still controls provider routing and the upstream request.
	name = strings.TrimSuffix(name, "-openai-compact")
	if i := strings.LastIndexByte(name, '-'); i >= 0 {
		switch name[i+1:] {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			name = name[:i]
		}
	}

	// Accept calendar dates only, so an arbitrary suffix or malformed
	// snapshot cannot silently inherit a pinned model's instructions.
	start := len(name) - len(time.DateOnly)
	if start > 0 && name[start-1] == '-' {
		if _, err := time.Parse(time.DateOnly, name[start:]); err == nil {
			return name[:start-1]
		}
	}
	return name
}

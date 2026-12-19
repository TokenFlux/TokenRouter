package openai

import (
	_ "embed"
	"regexp"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
)

// constants.go shares Codex model profiles across discovery, forwarding and
// probes. Only the final model name selects a template. Routing, billing and
// logging keep the original identifier.

const (
	// CodexUsageProbeModel bypasses provider mappings for OAuth quota discovery.
	CodexUsageProbeModel = clientmeta.CodexAutoReviewModel

	// NeutralCodingInstructions avoids attributing an unknown or mixed route
	// to a specific model or vendor.
	NeutralCodingInstructions = "You are a coding assistant. Follow the user's instructions and repository guidelines. Inspect relevant files before editing, preserve unrelated changes, and verify your work. Explain changes and any verification limits clearly."
)

// These prompts come from openai/codex rust-v0.177.4. The first three files
// store codex-rs/core/gpt_{5_codex,5_1,5_2}_prompt.md. The remaining files
// store model_messages.instructions_template from codex-rs/models-manager/models.json.
// Keep separate bindings for the two GPT-6.2 models even when their text agrees.
var (
	// instructionsGPT5Codex contains the GPT-5-Codex base prompt.
	//
	//go:embed instructions.txt
	instructionsGPT5Codex string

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

	// Keys are normalized by codexPromptModelID. In particular, the -max
	// suffix on gpt-5.1-codex-max resolves to the gpt-5.1-codex entry.
	codexInstructionProfiles = map[string]codexInstructionProfile{
		clientmeta.CodexAutoReviewModel: {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"codex-mini-latest":             {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5-codex":                   {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5.1-codex":                 {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5.1-codex-mini":            {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5.2-codex":                 {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5.3-codex":                 {template: instructionsGPT5Codex, requireOnPassthrough: true},
		"gpt-5.3-codex-spark":           {template: instructionsGPT5Codex, requireOnPassthrough: true},

		"gpt-5.1":             {template: instructionsGPT51},
		"gpt-5.1-chat-latest": {template: instructionsGPT51},
		"gpt-5.2":             {template: instructionsGPT52},
		"gpt-5.2-chat-latest": {template: instructionsGPT52},
		"gpt-5.2-pro":         {template: instructionsGPT52},
		"gpt-5.5":             {template: instructionsGPT55},
		"gpt-5.6-sol":         {template: instructionsGPT56, requireOnPassthrough: true},
		"gpt-5.6-terra":       {template: instructionsGPT56, requireOnPassthrough: true},
		"gpt-5.6-luna":        {template: instructionsGPT56, requireOnPassthrough: true},

		"gpt-6":         {template: instructionsGPT6Astra, requireOnPassthrough: true},
		"gpt-6-astra":   {template: instructionsGPT6Astra, requireOnPassthrough: true},
		"gpt-6-sol":     {template: instructionsGPT6Sol, requireOnPassthrough: true},
		"gpt-6-luna":    {template: instructionsGPT6Luna, requireOnPassthrough: true},
		"gpt-6.1-sol":   {template: instructionsGPT61Sol, requireOnPassthrough: true},
		"gpt-6.1-terra": {template: instructionsGPT61Terra, requireOnPassthrough: true},
		"gpt-6.2-astra": {template: instructionsGPT62Astra, requireOnPassthrough: true},
		"gpt-6.2-sol":   {template: instructionsGPT62Sol, requireOnPassthrough: true},
		"gpt-6.3-astra": {template: instructionsGPT63Astra, requireOnPassthrough: true},
		"gpt-6-terra":   {requireOnPassthrough: true},
	}

	// Numeric GPT-6 releases need OAuth validation before a template ships.
	gpt6MinorModel = regexp.MustCompile(`^gpt-6\.[0-9]+(-.+)?$`)
)

// codexInstructionProfile keeps template choice independent from OAuth
// validation. A model may have a template without requiring it on passthrough.
type codexInstructionProfile struct {
	template             string // unmodified embedded instructions
	requireOnPassthrough bool   // validate or supply OAuth instructions
}

// CodexBaseInstructionsForModel returns the registered template verbatim.
// Unknown names and blank templates use the same neutral prompt on all paths.
// @project-doc docs/interfaces/openai_upstream.md#codex_instructions
func CodexBaseInstructionsForModel(model string) string {
	return codexProfileForModel(model).template
}

// codexProfileForModel resolves one normalized identity. A missing template
// never changes whether the provider requires passthrough validation.
func codexProfileForModel(model string) codexInstructionProfile {
	name := codexPromptModelID(model)
	profile, known := codexInstructionProfiles[name]
	if !known {
		profile.requireOnPassthrough = gpt6MinorModel.MatchString(name)
	}
	if strings.TrimSpace(profile.template) == "" {
		profile.template = NeutralCodingInstructions
	}
	return profile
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

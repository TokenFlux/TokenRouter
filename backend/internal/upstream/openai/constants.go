package openai

import (
	_ "embed"
	"strings"
)

// constants.go selects embedded Codex instructions by model and defines default
// provider probe models. GPT-6 Astra, GPT-6.1 Sol, and GPT-6.1 Terra share their
// alias lookup with passthrough, where recognizing a model also controls
// whether the gateway fills omitted instructions or rejects an invalid value.
//
// The lookup identifies a family independently of prompt availability. A
// recognized model still requires instructions if its embedded text is blank,
// so selection then uses the general fallback. For other models, Codex names
// take precedence over GPT-5 version prefixes, and GPT-5.5 supplies the
// fallback for models without dedicated text.

// Probe models select ordinary inference and quota-query compatibility targets;
// callers may override the inference model when testing a configured provider.
const (
	// DefaultTestModel is the default model for OpenAI provider probes.
	DefaultTestModel = "gpt-5.4"

	// CodexUsageProbeModel is the compatibility model for OAuth quota probes.
	CodexUsageProbeModel = "codex-auto-review"
)

// Embedded instruction strings retain their authored contents; model selection
// checks availability and returns the prompt appropriate to the requested family.
var (
	// DefaultInstructions contains the embedded GPT-5-Codex base prompt.
	//
	//go:embed instructions.txt
	DefaultInstructions string

	// instructionsGPT51 is the embedded GPT-5.1 coding prompt. Model selection also
	// uses the GPT-5.2 and GPT-5.5 prompts below; GPT-5.5 covers models without a dedicated prompt.
	//
	//go:embed instructions_gpt5_1.txt
	instructionsGPT51 string

	//go:embed instructions_gpt5_2.txt
	instructionsGPT52 string

	//go:embed instructions_gpt5_5.txt
	instructionsGPT55 string

	// instructionsGPT6Astra comes from openai/codex models.json at 121f91fd5d9d,
	// as vendored in sub2api's instructions_gpt6_astra.txt.
	//
	//go:embed instructions_gpt6_astra.txt
	instructionsGPT6Astra string

	// instructionsGPT61Sol is model_messages.instructions_template from
	// openai/codex models.json at b1e72963c3b71a9265a551e54beff078384efed9,
	// extracted from sub2api's codex_gpt61_sol.json for direct embedding.
	//
	//go:embed instructions_gpt6_1_sol.txt
	instructionsGPT61Sol string

	// instructionsGPT61Terra is model_messages.instructions_template from
	// openai/codex models.json at 126a0ee92ed2c5e73cd8a8f7e37563e8527552d7,
	// extracted from sub2api's codex_gpt61_terra.json for direct embedding.
	//
	//go:embed instructions_gpt6_1_terra.txt
	instructionsGPT61Terra string
)

// latestCodexInstructions returns the latest embedded prompt, selecting
// DefaultInstructions when it is blank. The selected string is returned as
// embedded, so whitespace checking does not rewrite prompt content.
func latestCodexInstructions() string {
	if v := strings.TrimSpace(instructionsGPT55); v != "" {
		return instructionsGPT55
	}
	// A blank latest prompt still needs usable synthesized instructions; the
	// Codex base prompt supplies that recovery value without altering embedded text.
	return DefaultInstructions
}

// CodexBaseInstructionsForModel selects an embedded prompt for the supplied
// model name. GPT-6 Astra, GPT-6.1 Sol, and GPT-6.1 Terra accept provider
// prefixes and use their dedicated text when available. For the remaining names,
// a Codex name takes precedence over the GPT-5 version prefixes. Unknown models
// and matched families with missing dedicated text use latestCodexInstructions
// so callers can still synthesize the request's instructions.
func CodexBaseInstructionsForModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if instructions, matched := gpt6CodexInstructions(m); matched {
		if strings.TrimSpace(instructions) != "" {
			return instructions
		}
		// A matched family with a blank prompt still needs usable instructions,
		// so use the same fallback as for models without dedicated text.
		return latestCodexInstructions()
	}

	switch {
	case strings.Contains(m, "codex"):
		return DefaultInstructions
	case strings.HasPrefix(m, "gpt-5.5"):
		return latestCodexInstructions()
	case strings.HasPrefix(m, "gpt-5.2"):
		if v := strings.TrimSpace(instructionsGPT52); v != "" {
			return instructionsGPT52
		}
	case strings.HasPrefix(m, "gpt-5.1"):
		if v := strings.TrimSpace(instructionsGPT51); v != "" {
			return instructionsGPT51
		}
	}
	// Unknown families and blank GPT-5 prompts use the latest available
	// instruction body so OAuth requests still receive a usable default.
	return latestCodexInstructions()
}

// gpt6CodexInstructions returns the embedded prompt and whether a lowercase
// name belongs to a supported GPT-6 or GPT-6.x family. Astra, Sol, and Terra
// variants across 6.1, 6.2, 6.3, and later minor versions select their family
// instructions, while other GPT-6.x variants return an empty prompt with
// matched=true so OAuth passthrough still enforces or synthesizes instructions.
func gpt6CodexInstructions(model string) (string, bool) {
	// Normalize GPT-6 spellings in this lookup so callers keep the original
	// name for existing GPT-5 and Codex matching.
	model = strings.TrimSpace(model[strings.LastIndexByte(model, '/')+1:])
	model = strings.ReplaceAll(model, "_", "-")
	model = strings.Join(strings.Fields(model), "-")
	for strings.Contains(model, "--") {
		model = strings.ReplaceAll(model, "--", "-")
	}

	rest, hasMinor, ok := parseGPT6VersionSuffix(model)
	if !ok {
		return "", false
	}
	switch {
	case !hasMinor && rest == "":
		return instructionsGPT6Astra, true
	case rest == "astra", strings.HasPrefix(rest, "astra-"):
		return instructionsGPT6Astra, true
	case hasMinor && isGPT6VariantSuffix(rest, "sol"):
		return instructionsGPT61Sol, true
	case hasMinor && isGPT6VariantSuffix(rest, "terra"):
		return instructionsGPT61Terra, true
	case hasMinor:
		return "", true
	case isGPT6VariantSuffix(rest, "sol"), isGPT6VariantSuffix(rest, "terra"), isGPT6VariantSuffix(rest, "luna"):
		return "", true
	default:
		return "", false
	}
}

// parseGPT6VersionSuffix parses "gpt-6", "gpt-6-<rest>", and
// "gpt-6.<minor>[-<rest>]" names, reporting the trailing variant segment,
// whether a numeric minor version was present, and whether model belongs to a
// syntactically valid GPT-6 prefix.
func parseGPT6VersionSuffix(model string) (rest string, hasMinor bool, ok bool) {
	if model == "gpt-6" {
		return "", false, true
	}
	if suffix, found := strings.CutPrefix(model, "gpt-6-"); found {
		return suffix, false, suffix != ""
	}
	afterDot, found := strings.CutPrefix(model, "gpt-6.")
	if !found || afterDot == "" {
		return "", false, false
	}
	digits := 0
	for digits < len(afterDot) && afterDot[digits] >= '0' && afterDot[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return "", false, false
	}
	if digits == len(afterDot) {
		return "", true, true
	}
	if afterDot[digits] != '-' || digits+1 >= len(afterDot) {
		return "", false, false
	}
	return afterDot[digits+1:], true, true
}

// isGPT6VariantSuffix reports whether rest names variant directly or appends a
// recognized effort or Compact suffix to variant.
func isGPT6VariantSuffix(rest, variant string) bool {
	if rest == variant {
		return true
	}
	suffix, ok := strings.CutPrefix(rest, variant+"-")
	if !ok {
		return false
	}
	switch suffix {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
		return true
	default:
		return false
	}
}

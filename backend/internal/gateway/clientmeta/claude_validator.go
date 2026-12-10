package clientmeta

import (
	"regexp"
	"strings"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// claude_validator.go recognizes Claude Code request formats and classifies
// official launch surfaces from User-Agent, headers, and payload features.
// Claude Code identification affects request mimicry and group or provider
// client restrictions, so ordinary Messages requests need matching payload and
// header features as well as the CLI User-Agent. Auxiliary count-token and
// marked Haiku probes use a smaller set of checks because they can omit the
// ordinary system prompt. These features are supplied by the requester and
// classify its format and launch surface.
//
// System-prompt recognition accepts identity-template similarity, leading
// official multi-paragraph prompt prefixes, billing attribution with an
// entrypoint, or a structured security-monitor prompt. When both a
// parenthesized User-Agent entrypoint and a non-unknown billing entrypoint are
// present on Messages, their classified surfaces must agree so header overrides
// cannot relabel another launch surface. Monitor recognition examines one
// complete text block at a time, allowing separate context blocks before or
// after it. Template scoring counts repeated rune bigrams as a multiset so
// repeated pairs contribute only their shared multiplicity.

// Client recognition constants control the accepted prompt forms and similarity
// threshold used after the CLI User-Agent check passes.
const (
	// Security-monitor detection uses these markers while allowing other prompt
	// wording to vary.
	claudeCodeSecurityMonitorPromptPrefix = "You are a security monitor for autonomous AI coding agents."
	// claudeCodeSecurityMonitorPromptMinLen measures bytes, so short classifier
	// prefixes need the complete prompt body before monitor recognition can pass.
	claudeCodeSecurityMonitorPromptMinLen = 10_000

	// claudeCodeBillingHeaderPrefix identifies the billing-attribution block in
	// Claude Code system prompts. This block identifies subrequests that lack
	// identity text. Fixed auxiliary requests have separate detection rules.
	// See protocol/convert/markers.go for the corresponding protocol conversion.
	claudeCodeBillingHeaderPrefix = wire.ClaudeCodeBillingHeaderPrefix
	// claudeCodeEntrypointMarker detects the presence of an entrypoint field.
	// Entrypoint values such as cli, claude-vscode, jetbrains, and sdk can be
	// supplied by the requester.
	claudeCodeEntrypointMarker = wire.ClaudeCodeEntrypointMarker

	// ClaudeCodeSystemPromptThreshold is the minimum Dice similarity accepted
	// for identity templates.
	ClaudeCodeSystemPromptThreshold = 0.5

	// ClaudeCodeSecurityMonitorPrefix exposes the detection prefix for
	// compatibility checks.
	ClaudeCodeSecurityMonitorPrefix = claudeCodeSecurityMonitorPromptPrefix
)

// Client recognition patterns and prompt templates supply the fixed format
// evidence checked by the validator and its similarity calculation.
var (
	// claudeCodeUAPattern accepts a case-insensitive CLI prefix and three numeric
	// version components, allowing trailing client details after the matched prefix.
	claudeCodeUAPattern = regexp.MustCompile(`(?i)^claude-cli/\d+\.\d+\.\d+`)

	// systemPromptThreshold is the minimum template score for identifying an
	// ordinary prompt when the billing and monitor recognizers do not match.
	systemPromptThreshold = ClaudeCodeSystemPromptThreshold

	// claudeCodeSystemPrompts are identity and auxiliary prompt fragments compared
	// with whitespace-normalized request text during client-format recognition.
	claudeCodeSystemPrompts = []string{
		// claudeOtherSystemPrompt1 - Primary
		"You are Claude Code, Anthropic's official CLI for Claude.",

		// claudeOtherSystemPrompt3 - Agent SDK
		"You are a Claude agent, built on Anthropic's Claude Agent SDK.",

		// claudeOtherSystemPrompt4 - Compact Agent SDK
		"You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK.",

		// exploreAgentSystemPrompt
		"You are a file search specialist for Claude Code, Anthropic's official CLI for Claude.",

		// claudeOtherSystemPromptCompact: conversation summarization.
		"You are a helpful AI assistant tasked with summarizing conversations.",

		// claudeOtherSystemPrompt2 is a recognition fragment within the longer system prompt.
		"You are an interactive CLI tool that helps users",
	}

	// claudeCodeEntrypointPattern bounds raw entrypoint tokens extracted from
	// User-Agent trailers and billing attribution blocks.
	claudeCodeEntrypointPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

	// claudeCodeSystemPromptPrefixes recognize multi-paragraph single-block
	// official prompts (such as coordinator mode and built-in subagents) whose
	// long bodies dilute full-block Dice similarity when billing attribution is disabled.
	claudeCodeSystemPromptPrefixes = []string{
		"You are Claude Code, Anthropic's official CLI for Claude.",
		"You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK.",
		"You are Claude Code, an AI assistant that orchestrates software engineering tasks across multiple workers.",
		"You are a Claude agent, built on Anthropic's Claude Agent SDK.",
		"You are an agent for Claude Code, Anthropic's official CLI for Claude.",
		"You are a file search specialist for Claude Code, Anthropic's official CLI for Claude.",
		"You are a software architect and planning specialist for Claude Code.",
		"You are a web-reading specialist for Claude Code, Anthropic's official CLI for Claude.",
		"You are a status line setup agent for Claude Code.",
		"You are the Claude guide agent. Your primary responsibility is helping users understand and use Claude Code",
		"You are a worker agent executing a task assigned by the coordinator.",
		"You are an artifact comment-thread analyst for Claude Code.",
		"You are an interactive CLI tool that helps users with software engineering tasks.",
		"You are selecting memories that will be useful to Claude Code",
		"You are evaluating a stop-condition hook in Claude Code.",
		"You are evaluating a hook in Claude Code.",
		"You are verifying a stop condition in Claude Code.",
		"You are an expert reviewer of auto mode classifier rules for Claude Code.",
		"You are helping a power user generate an onboarding guide for teammates who are new to Claude Code.",
	}

	// claudeCodeSecurityMonitorCommonMarkers are structural headings and tags
	// shared by both pre-2.1.333 and 2.1.333+ Auto Mode security monitor prompts.
	claudeCodeSecurityMonitorCommonMarkers = []string{
		"## Threat Model",
		"- `<transcript>`:",
		"## Classification Process",
		"## Output Format",
		"<block>no</block>",
	}

	// claudeCodeSecurityMonitorLegacyMarkers identify pre-2.1.333 monitor prompts
	// that structure rules under level-two block headings without category tags.
	claudeCodeSecurityMonitorLegacyMarkers = []string{
		"## HARD BLOCK",
		"## SOFT BLOCK",
		"<block>yes</block><reason>",
	}

	// claudeCodeSecurityMonitorCategorizedMarkers identify 2.1.333+ monitor prompts
	// that declare bold HARD/SOFT BLOCK tiers and emit a <category> XML element.
	claudeCodeSecurityMonitorCategorizedMarkers = []string{
		"**HARD BLOCK**",
		"**SOFT BLOCK**",
		"<block>yes</block><category>",
		"</category><reason>",
	}

	// claudeCodeKnownOtherEntrypoints enumerates first-party non-SDK automation
	// and hosted entrypoints so agent-sdk trailer fallback does not misclassify them.
	claudeCodeKnownOtherEntrypoints = map[string]bool{
		"claude-code-github-action": true,
		"mcp":                       true,
		"bench":                     true,
		"claude-security":           true,
		"remote":                    true,
		"claude-in-slack":           true,
		"claude_in_slack":           true,
		"claude-in-teams":           true,
	}
)

// ClaudeCodeValidator recognizes Claude Code request headers and payloads.
// These requester-supplied markers identify client format, not authenticated provenance.
type ClaudeCodeValidator struct{}

// ClaudeCodeValidationInput contains client metadata extracted synchronously by HTTP handlers.
type ClaudeCodeValidationInput struct {
	Path             string // HTTP request path
	UserAgent        string // client User-Agent value
	XApp             string // client X-App value
	AnthropicBeta    string // requested Anthropic beta markers
	AnthropicVersion string // requested Anthropic protocol version
	// MaxTokensOneHaiku marks a probe identified by the caller's model and token
	// checks. Validate still requires a matching CLI User-Agent before accepting it.
	MaxTokensOneHaiku bool
}

// IsClaudeCodeClient checks the CLI User-Agent and metadata identity format for
// ingress and mimicry decisions. Both predicates need to pass for this result;
// forwarding callers can also consult separately validated context or proxied
// request evidence. Metadata accepts both formats recognized by the Anthropic parser.
func IsClaudeCodeClient(userAgent, metadataUserID string) bool {
	return claudeCodeUAPattern.MatchString(userAgent) && wire.ParseMetadataUserID(metadataUserID) != nil
}

// NewClaudeCodeValidator constructs a stateless validator for ingress client-format checks.
func NewClaudeCodeValidator() *ClaudeCodeValidator {
	return &ClaudeCodeValidator{}
}

// Validate checks the CLI User-Agent before applying path-specific payload checks.
// It delegates to ClassifyRequest and discards the specific launch surface for
// callers that only require binary Claude Code format acceptance.
func (v *ClaudeCodeValidator) Validate(input ClaudeCodeValidationInput, body map[string]any) bool {
	_, ok := v.ClassifyRequest(input, body)
	return ok
}

// ClassifyRequest validates Claude Code request features and returns the
// classified client surface (`cli`, `desktop`, `vscode`, `sdk`, or `other`).
// Non-Messages paths, count_tokens, and marked Haiku probes classify directly
// from the validated CLI User-Agent because they can omit ordinary Messages
// prompts and metadata.
//
// Ordinary Messages requests also require a recognized system prompt, nonempty
// X-App, anthropic-beta, and anthropic-version headers, and valid
// metadata.user_id. When both a parenthesized User-Agent entrypoint and a
// non-unknown billing attribution entrypoint are present, conflicting surface
// classifications reject the request.
func (v *ClaudeCodeValidator) ClassifyRequest(input ClaudeCodeValidationInput, body map[string]any) (wire.ClaudeCodeClientType, bool) {
	ua := input.UserAgent
	if !claudeCodeUAPattern.MatchString(ua) {
		return "", false
	}
	uaEntrypoint, hasUAEntrypoint, hasAgentSDK := parseClaudeCodeUAEntrypoint(ua)
	uaSurface, uaValid := classifyClaudeCodeEntrypoint(uaEntrypoint, hasAgentSDK)
	if hasUAEntrypoint && !uaValid {
		return "", false
	}

	// Auxiliary paths lack the ordinary Messages payload. The validated CLI
	// header identifies their client format and surface without body checks.
	path := input.Path
	if !strings.Contains(path, "messages") || isMessagesCountTokensPath(path) || input.MaxTokensOneHaiku {
		return uaSurface, true
	}

	promptMatched, billingEntrypoint := v.matchClaudeCodeSystemPrompt(body)
	if !promptMatched {
		return "", false
	}

	// Required headers need nonempty values.
	if input.XApp == "" || input.AnthropicBeta == "" || input.AnthropicVersion == "" {
		return "", false
	}

	if body == nil {
		return "", false
	}

	metadata, ok := body["metadata"].(map[string]any)
	if !ok {
		return "", false
	}

	userID, ok := metadata["user_id"].(string)
	if !ok || userID == "" {
		return "", false
	}

	if wire.ParseMetadataUserID(userID) == nil {
		return "", false
	}

	if billingEntrypoint != "" && billingEntrypoint != "unknown" {
		billingSurface, billingValid := classifyClaudeCodeEntrypoint(billingEntrypoint, hasAgentSDK)
		if !billingValid {
			return "", false
		}
		// Reject requests whose header entrypoint and payload billing attribution
		// claim different official surfaces.
		if hasUAEntrypoint && uaSurface != billingSurface {
			return "", false
		}
		return billingSurface, true
	}

	return uaSurface, true
}

// isMessagesCountTokensPath reports whether the path has the Messages counting suffix.
func isMessagesCountTokensPath(path string) bool {
	return strings.HasSuffix(path, "/messages/count_tokens")
}

// hasClaudeCodeSystemPrompt reports whether body contains a recognized Claude
// Code system prompt, discarding any extracted billing entrypoint.
func (v *ClaudeCodeValidator) hasClaudeCodeSystemPrompt(body map[string]any) bool {
	matched, _ := v.matchClaudeCodeSystemPrompt(body)
	return matched
}

// matchClaudeCodeSystemPrompt recognizes security-monitor markers, billing
// attribution blocks, official multi-paragraph prompt prefixes, or identity
// templates meeting the Dice threshold, and extracts any cc_entrypoint value.
//
// Scanning continues across system blocks when an identity prompt appears
// before a billing block so entrypoint consistency checks still observe
// billing attribution whenever the payload carries one.
func (v *ClaudeCodeValidator) matchClaudeCodeSystemPrompt(body map[string]any) (bool, string) {
	if body == nil {
		return false, ""
	}

	if _, ok := body["model"].(string); !ok {
		return false, ""
	}

	systemEntries, ok := body["system"].([]any)
	if !ok {
		return false, ""
	}

	matched := isClaudeCodeSecurityMonitorPrompt(systemEntries)
	var billingEntrypoint string

	for _, entry := range systemEntries {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}

		text, ok := entryMap["text"].(string)
		if !ok || text == "" {
			continue
		}

		// Billing attribution identifies subrequests that omit ordinary identity
		// banners and supplies the payload entrypoint used for surface checks.
		if strings.HasPrefix(text, claudeCodeBillingHeaderPrefix) &&
			strings.Contains(text, claudeCodeEntrypointMarker) {
			if ep := extractBillingHeaderEntrypoint(text); ep != "" {
				matched = true
				if billingEntrypoint == "" {
					billingEntrypoint = ep
				}
				continue
			}
		}

		if matched {
			continue
		}

		if hasClaudeCodePromptPrefix(text) || v.BestSimilarityScore(text) >= systemPromptThreshold {
			matched = true
		}
	}

	return matched, billingEntrypoint
}

// parseClaudeCodeUAEntrypoint extracts the optional launch entrypoint and
// agent-sdk marker from `claude-cli/<ver> (external, <entrypoint>[, ...])`.
// When the header omits a parenthesized external or internal trailer, explicit
// is false so callers fall back to legacy CLI classification without failing validation.
func parseClaudeCodeUAEntrypoint(ua string) (entrypoint string, explicit bool, hasAgentSDK bool) {
	_, rest, hasOpen := strings.Cut(ua, "(")
	if !hasOpen {
		return "", false, false
	}
	inner, _, hasClose := strings.Cut(rest, ")")
	if !hasClose {
		return "", false, false
	}
	parts := strings.Split(inner, ",")
	for _, rawPart := range parts {
		token := strings.ToLower(strings.TrimSpace(rawPart))
		if strings.HasPrefix(token, "agent-sdk/") && len(token) > len("agent-sdk/") {
			hasAgentSDK = true
		}
	}
	if len(parts) >= 2 {
		scope := strings.ToLower(strings.TrimSpace(parts[0]))
		if scope == "external" || scope == "internal" {
			candidate := strings.ToLower(strings.TrimSpace(parts[1]))
			if candidate != "" {
				return candidate, true, hasAgentSDK
			}
		}
	}
	return "", false, hasAgentSDK
}

// extractBillingHeaderEntrypoint parses `cc_entrypoint=<value>` up to a
// trailing semicolon or whitespace boundary in a billing attribution block.
// It returns an empty string when the marker or its assigned token is absent.
func extractBillingHeaderEntrypoint(text string) string {
	_, after, found := strings.Cut(text, claudeCodeEntrypointMarker)
	if !found {
		return ""
	}
	end := len(after)
	for i := range len(after) {
		if after[i] == ';' || after[i] == ' ' || after[i] == '\t' || after[i] == '\r' || after[i] == '\n' {
			end = i
			break
		}
	}
	return strings.ToLower(strings.TrimSpace(after[:end]))
}

// classifyClaudeCodeEntrypoint maps a normalized entrypoint token and optional
// agent-sdk UA marker to one of the five official Claude Code client surfaces.
// Empty entrypoints default to SDK when hasAgentSDK is set or CLI otherwise,
// while non-empty tokens outside claudeCodeEntrypointPattern return false.
func classifyClaudeCodeEntrypoint(entrypoint string, hasAgentSDK bool) (wire.ClaudeCodeClientType, bool) {
	ep := strings.ToLower(strings.TrimSpace(entrypoint))
	if ep == "" {
		if hasAgentSDK {
			return wire.ClaudeCodeClientSDK, true
		}
		return wire.ClaudeCodeClientCLI, true
	}
	if !claudeCodeEntrypointPattern.MatchString(ep) {
		return "", false
	}

	switch {
	case ep == "cli" || ep == "ssh-remote" || ep == "local_projects":
		return wire.ClaudeCodeClientCLI, true
	case ep == "claude-desktop" || ep == "claude-desktop-3p" ||
		ep == "local-agent" || ep == "local_agent" ||
		ep == "claude-coworker" || ep == "claude-coworker-terminal" ||
		hasLowerAlphaDashSuffix(ep, "claude-desktop-3p-") ||
		hasLowerAlphaDashSuffix(ep, "local-agent-"):
		return wire.ClaudeCodeClientDesktop, true
	case ep == "claude-vscode" || ep == "vscode" || ep == "jetbrains" || ep == "claude-jetbrains":
		return wire.ClaudeCodeClientVSCode, true
	case ep == "sdk-cli" || ep == "sdk-ts" || ep == "sdk-py" || ep == "sdk":
		return wire.ClaudeCodeClientSDK, true
	case claudeCodeKnownOtherEntrypoints[ep] || strings.HasPrefix(ep, "remote_"):
		return wire.ClaudeCodeClientOther, true
	case hasAgentSDK:
		return wire.ClaudeCodeClientSDK, true
	default:
		return wire.ClaudeCodeClientOther, true
	}
}

// hasLowerAlphaDashSuffix reports whether value begins with prefix followed by
// one or more lowercase ASCII letters, matching host-assigned 3P Desktop names.
// Empty suffixes and non-letter characters such as digits or hyphens return false.
func hasLowerAlphaDashSuffix(value, prefix string) bool {
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	suffix := value[len(prefix):]
	if suffix == "" {
		return false
	}
	for i := range len(suffix) {
		if suffix[i] < 'a' || suffix[i] > 'z' {
			return false
		}
	}
	return true
}

// hasClaudeCodePromptPrefix checks whitespace-normalized text against official
// leading identity prefixes used by multi-paragraph single-block prompts.
// Empty or whitespace-only text returns false without scanning prefix templates.
func hasClaudeCodePromptPrefix(text string) bool {
	normalized := strings.ToLower(normalizePrompt(text))
	if normalized == "" {
		return false
	}
	for _, prefix := range claudeCodeSystemPromptPrefixes {
		if strings.HasPrefix(normalized, strings.ToLower(normalizePrompt(prefix))) {
			return true
		}
	}
	return false
}

// isClaudeCodeSecurityMonitorPrompt checks individual system blocks, allowing
// the CLI to add conversation context before or after the monitor prompt.
// A matching text block needs the fixed prefix, byte-length minimum, and every
// structural marker. Markers split between different blocks cannot satisfy it.
func isClaudeCodeSecurityMonitorPrompt(systemEntries []any) bool {
	for _, rawEntry := range systemEntries {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}

		entryType, ok := entry["type"].(string)
		if !ok || entryType != "text" {
			continue
		}

		// A prefix alone also appears in shorter or altered classifier prompts.
		// The minimum byte length and complete marker set constrain monitor recognition.
		text, ok := entry["text"].(string)
		if !ok || len(text) < claudeCodeSecurityMonitorPromptMinLen ||
			!strings.HasPrefix(text, claudeCodeSecurityMonitorPromptPrefix) {
			continue
		}

		if hasAllClaudeCodeSecurityMonitorMarkers(text) {
			return true
		}
	}

	return false
}

// hasAllClaudeCodeSecurityMonitorMarkers checks that text contains every common
// monitor marker plus a complete legacy or 2.1.333+ categorized rule marker set.
func hasAllClaudeCodeSecurityMonitorMarkers(text string) bool {
	if !containsAllSubstrings(text, claudeCodeSecurityMonitorCommonMarkers) {
		return false
	}
	return containsAllSubstrings(text, claudeCodeSecurityMonitorLegacyMarkers) ||
		containsAllSubstrings(text, claudeCodeSecurityMonitorCategorizedMarkers)
}

// containsAllSubstrings reports whether text contains every marker in markers.
func containsAllSubstrings(text string, markers []string) bool {
	for _, marker := range markers {
		if !strings.Contains(text, marker) {
			return false
		}
	}

	return true
}

// BestSimilarityScore returns the highest Dice similarity against the Claude Code templates.
// Whitespace is normalized before comparison, and DiceCoefficient handles case
// folding. Empty input obtains zero against the nonempty configured templates.
func (v *ClaudeCodeValidator) BestSimilarityScore(text string) float64 {
	normalizedText := normalizePrompt(text)
	bestScore := 0.0

	for _, template := range claudeCodeSystemPrompts {
		normalizedTemplate := normalizePrompt(template)
		score := DiceCoefficient(normalizedText, normalizedTemplate)
		if score > bestScore {
			bestScore = score
		}
	}

	return bestScore
}

// normalizePrompt returns prompt text with trimmed, collapsed whitespace between words.
func normalizePrompt(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// DiceCoefficient returns the Sorensen-Dice similarity of case-folded rune bigrams.
// Equal input strings return one immediately, including equal empty strings;
// differing inputs with no usable bigrams return zero.
//
// Each input is lowercased and represented by adjacent rune pairs with their
// multiplicities. The intersection adds the smaller count for each shared pair,
// so one repeated pair cannot match more occurrences than the other input has.
// Dividing twice that intersection by both total pair counts yields the score
// used for identity-template recognition.
func DiceCoefficient(a, b string) float64 {
	if a == b {
		return 1.0
	}

	// Differing strings need an adjacent pair for a meaningful similarity score.
	// The byte guard handles ASCII single characters; the later empty-bigram guard
	// covers inputs containing just one multibyte rune.
	if len(a) < 2 || len(b) < 2 {
		return 0.0
	}

	bigramsA := getBigrams(a)
	bigramsB := getBigrams(b)

	if len(bigramsA) == 0 || len(bigramsB) == 0 {
		return 0.0
	}

	intersection := 0
	// For example, abab and ab share one ab pair among four total pairs.
	// Limiting each shared count keeps their score at one half despite the repeated pair.
	for bigram, countA := range bigramsA {
		if countB, exists := bigramsB[bigram]; exists {
			if countA < countB {
				intersection += countA
			} else {
				intersection += countB
			}
		}
	}

	totalA := 0
	for _, count := range bigramsA {
		totalA += count
	}
	totalB := 0
	for _, count := range bigramsB {
		totalB += count
	}

	return float64(2*intersection) / float64(totalA+totalB)
}

// getBigrams counts adjacent rune pairs after lowercasing the string.
func getBigrams(s string) map[string]int {
	bigrams := make(map[string]int)
	runes := []rune(strings.ToLower(s))

	for i := range len(runes) - 1 {
		bigram := string(runes[i : i+2])
		bigrams[bigram]++
	}

	return bigrams
}

// ValidateUserAgent checks the CLI prefix without reading a request body.
func (v *ClaudeCodeValidator) ValidateUserAgent(ua string) bool {
	return claudeCodeUAPattern.MatchString(ua)
}

// ExtractVersion returns the three numeric release components from a leading
// CLI User-Agent. It accepts case variants and trailing suffixes through
// ExtractClaudeCLIVersion, returning an empty string for an unmatched prefix.
func (v *ClaudeCodeValidator) ExtractVersion(ua string) string {
	return ExtractClaudeCLIVersion(ua)
}

// IsHaikuProbe reports whether a single-token request names a Haiku model.
func IsHaikuProbe(model string, maxTokens int) bool {
	return maxTokens == 1 && strings.Contains(strings.ToLower(model), "haiku")
}

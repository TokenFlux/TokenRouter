package protocol

import (
	"fmt"
	"slices"
	"strings"
)

// claude_code_client.go defines persisted Claude Code client-surface identifiers
// and evaluates client-restriction allowlists shared by group admission and
// provider candidate filtering. Official Claude Code traffic arrives from
// distinct launch surfaces including the terminal CLI, Desktop workspace, VS
// Code extension, Agent SDK, and hosted or CI integrations.
//
// Persisting a canonical list of allowed surfaces lets groups and providers
// restrict traffic selectively while sharing one normalization and matching
// contract across storage, snapshots, and scheduling. Normalization preserves
// nil slices separately from empty slices so unmigrated snapshots admit all
// five official surfaces whereas an explicit empty allowlist rejects every client.

// These identifiers name the official Claude Code client surfaces persisted in
// group columns, provider Extra maps, and authentication snapshots.
const (
	ClaudeCodeClientCLI     ClaudeCodeClientType = "cli"     // interactive and remote terminal CLI
	ClaudeCodeClientDesktop ClaudeCodeClientType = "desktop" // Claude Desktop Code and local-agent workspaces
	ClaudeCodeClientVSCode  ClaudeCodeClientType = "vscode"  // VS Code and IDE extension harnesses
	ClaudeCodeClientSDK     ClaudeCodeClientType = "sdk"     // TypeScript, Python, and CLI Agent SDK runners
	ClaudeCodeClientOther   ClaudeCodeClientType = "other"   // GitHub Action, MCP, remote, and other official surfaces
)

// canonicalClaudeCodeClientTypes defines the deterministic persistence and UI
// display order used when normalizing or defaulting allowed client selections.
var canonicalClaudeCodeClientTypes = []ClaudeCodeClientType{
	ClaudeCodeClientCLI,
	ClaudeCodeClientDesktop,
	ClaudeCodeClientVSCode,
	ClaudeCodeClientSDK,
	ClaudeCodeClientOther,
}

// ClaudeCodeClientType identifies a classified official Claude Code client surface.
type ClaudeCodeClientType string

// AllClaudeCodeClientTypes returns a newly allocated slice of all supported
// Claude Code client types in canonical persistence order.
func AllClaudeCodeClientTypes() []ClaudeCodeClientType {
	return slices.Clone(canonicalClaudeCodeClientTypes)
}

// ParseClaudeCodeClientType trims and case-folds raw into a canonical
// ClaudeCodeClientType, reporting false for blank or unrecognized spellings.
func ParseClaudeCodeClientType(raw string) (ClaudeCodeClientType, bool) {
	switch ClaudeCodeClientType(strings.ToLower(strings.TrimSpace(raw))) {
	case ClaudeCodeClientCLI:
		return ClaudeCodeClientCLI, true
	case ClaudeCodeClientDesktop:
		return ClaudeCodeClientDesktop, true
	case ClaudeCodeClientVSCode:
		return ClaudeCodeClientVSCode, true
	case ClaudeCodeClientSDK:
		return ClaudeCodeClientSDK, true
	case ClaudeCodeClientOther:
		return ClaudeCodeClientOther, true
	default:
		return "", false
	}
}

// NormalizeClaudeCodeClientTypes validates, deduplicates, and orders supplied
// client identifiers into canonical persistence order. A nil slice returns nil
// so callers can distinguish an omitted field from an explicit empty selection,
// while unknown or blank entries return an indexed validation error.
func NormalizeClaudeCodeClientTypes(values []ClaudeCodeClientType) ([]ClaudeCodeClientType, error) {
	if values == nil {
		return nil, nil
	}
	if len(values) == 0 {
		return []ClaudeCodeClientType{}, nil
	}
	selected := make(map[ClaudeCodeClientType]struct{}, len(values))
	for i, value := range values {
		parsed, ok := ParseClaudeCodeClientType(string(value))
		if !ok {
			return nil, fmt.Errorf("claude_code_allowed_clients[%d] contains unknown client type %q", i, value)
		}
		selected[parsed] = struct{}{}
	}
	out := make([]ClaudeCodeClientType, 0, len(selected))
	for _, candidate := range canonicalClaudeCodeClientTypes {
		if _, ok := selected[candidate]; ok {
			out = append(out, candidate)
		}
	}
	return out, nil
}

// NormalizeClaudeCodeClientTypeStrings converts raw string identifiers into a
// deduplicated, canonical ClaudeCodeClientType slice. Nil input returns nil and
// any unrecognized element stops conversion with an error.
func NormalizeClaudeCodeClientTypeStrings(values []string) ([]ClaudeCodeClientType, error) {
	if values == nil {
		return nil, nil
	}
	typed := make([]ClaudeCodeClientType, len(values))
	for i, value := range values {
		typed[i] = ClaudeCodeClientType(value)
	}
	return NormalizeClaudeCodeClientTypes(typed)
}

// AllowsClaudeCodeClient reports whether a detected request client satisfies a
// group or provider client restriction. Disabled restrictions admit every
// request, including non-Claude Code clients whose detected type is empty.
//
// When restricted is true, only recognized canonical client types can pass. A
// nil allowed slice admits all official Claude Code client surfaces so legacy
// unmigrated snapshots and zero-initialized test fixtures retain full Claude
// Code admission, whereas a non-nil empty slice rejects every client.
func AllowsClaudeCodeClient(restricted bool, allowed []ClaudeCodeClientType, detected ClaudeCodeClientType) bool {
	if !restricted {
		return true
	}
	canonical, ok := ParseClaudeCodeClientType(string(detected))
	if !ok {
		return false
	}
	if allowed == nil {
		return true
	}
	return slices.Contains(allowed, canonical)
}

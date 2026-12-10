package capability

import (
	"fmt"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// group.go defines and validates the client protocols and Claude Code client
// surfaces available for group admission and candidate filtering.
// Group client admission is independent of provider platform selection. Public
// entries come from the protocol catalogue, excluding upstream-only operations,
// so mixed groups can expose the same ordered choices while provider route
// resolution decides which candidates can execute each request. Claude Code
// surface aliases expose the protocol package's canonical categories to
// scheduling and routing callers that depend only on capability rules.

// Claude Code client-surface aliases forward the persisted protocol identifiers
// to routing and scheduler consumers.
const (
	ClaudeCodeClientCLI     = protocol.ClaudeCodeClientCLI     // interactive and remote terminal CLI
	ClaudeCodeClientDesktop = protocol.ClaudeCodeClientDesktop // Claude Desktop Code and local-agent workspaces
	ClaudeCodeClientVSCode  = protocol.ClaudeCodeClientVSCode  // VS Code and IDE extension harnesses
	ClaudeCodeClientSDK     = protocol.ClaudeCodeClientSDK     // TypeScript, Python, and CLI Agent SDK runners
	ClaudeCodeClientOther   = protocol.ClaudeCodeClientOther   // GitHub Action, MCP, remote, and other official surfaces
)

// canonicalGroupClientProtocols retains public protocol catalogue order for
// group selection and validation; upstream-only identifiers stay outside this
// admission list.
var canonicalGroupClientProtocols = buildCanonicalGroupClientProtocols()

// ClaudeCodeClientType aliases the persisted Claude Code client-surface type
// for routing and scheduler eligibility checks.
type ClaudeCodeClientType = protocol.ClaudeCodeClientType

// buildCanonicalGroupClientProtocols collects public protocol identifiers in
// catalogue order while omitting upstream-only entries.
func buildCanonicalGroupClientProtocols() []ProtocolID {
	out := []ProtocolID{}
	for _, entry := range protocolCatalog {
		if !entry.UpstreamOnly {
			out = append(out, entry.ID)
		}
	}
	return out
}

// AllClaudeCodeClientTypes returns all canonical Claude Code client surfaces in
// deterministic persistence order.
func AllClaudeCodeClientTypes() []ClaudeCodeClientType {
	return protocol.AllClaudeCodeClientTypes()
}

// NormalizeClaudeCodeClientTypes validates, deduplicates, and orders client
// surfaces using the protocol package's canonical rules.
func NormalizeClaudeCodeClientTypes(values []ClaudeCodeClientType) ([]ClaudeCodeClientType, error) {
	return protocol.NormalizeClaudeCodeClientTypes(values)
}

// AllowsClaudeCodeClient delegates client-restriction allowlist evaluation to
// the shared protocol predicate.
func AllowsClaudeCodeClient(restricted bool, allowed []ClaudeCodeClientType, detected ClaudeCodeClientType) bool {
	return protocol.AllowsClaudeCodeClient(restricted, allowed, detected)
}

// SupportedGroupClientProtocols returns a new slice of public protocol
// identifiers in catalogue order. The platform argument is retained for
// callers, and every group receives the same choices.
func SupportedGroupClientProtocols(_ string) []ProtocolID {
	return append([]ProtocolID{}, canonicalGroupClientProtocols...)
}

// DefaultGroupClientProtocols returns the three initially admitted text entries
// in a new slice. The platform argument does not affect these defaults;
// administrators separately enable other operations.
func DefaultGroupClientProtocols(_ string) []ProtocolID {
	return []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}
}

// ValidateGroupClientProtocols rejects unknown or duplicate client identifiers
// and returns a new slice in catalogue order. Platform does not restrict group
// admission, and an empty input produces an allocated empty selection.
func ValidateGroupClientProtocols(platform string, protocols []ProtocolID) ([]ProtocolID, error) {
	supported := make(map[ProtocolID]struct{})
	for _, protocol := range SupportedGroupClientProtocols(platform) {
		supported[protocol] = struct{}{}
	}
	known := make(map[ProtocolID]struct{}, len(canonicalGroupClientProtocols))
	for _, protocol := range canonicalGroupClientProtocols {
		known[protocol] = struct{}{}
	}

	seen := make(map[ProtocolID]struct{}, len(protocols))
	for i, protocol := range protocols {
		if _, ok := known[protocol]; !ok {
			return nil, fmt.Errorf("allowed_protocols[%d] contains unknown protocol %q", i, protocol)
		}
		if _, ok := supported[protocol]; !ok {
			return nil, fmt.Errorf("protocol %q is not supported by platform %q", protocol, platform)
		}
		if _, ok := seen[protocol]; ok {
			return nil, fmt.Errorf("protocol %q is duplicated", protocol)
		}
		seen[protocol] = struct{}{}
	}
	out := make([]ProtocolID, 0, len(seen))
	for _, protocol := range canonicalGroupClientProtocols {
		if _, ok := seen[protocol]; ok {
			out = append(out, protocol)
		}
	}
	return out, nil
}

// SetGroupClientProtocol enables or removes target and returns a new
// catalogue-ordered selection. Input duplicates and unknown identifiers are
// discarded during rebuilding, and the input slice remains unchanged.
func SetGroupClientProtocol(protocols []ProtocolID, target ProtocolID, enabled bool) []ProtocolID {
	selected := make(map[ProtocolID]struct{}, len(protocols)+1)
	for _, protocol := range protocols {
		selected[protocol] = struct{}{}
	}
	if enabled {
		selected[target] = struct{}{}
	} else {
		delete(selected, target)
	}
	out := make([]ProtocolID, 0, len(selected))
	for _, protocol := range canonicalGroupClientProtocols {
		if _, ok := selected[protocol]; ok {
			out = append(out, protocol)
		}
	}
	return out
}

// DefaultProtocolFallbacks returns a new empty conversion map for
// platform-independent group defaults. Missing source entries allow automatic
// conversion matching; callers insert an explicit empty list to require native
// execution.
func DefaultProtocolFallbacks(_ string) map[ProtocolID][]ProtocolID {
	return map[ProtocolID][]ProtocolID{}
}

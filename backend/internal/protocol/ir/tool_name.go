package ir

import (
	"crypto/sha256"
	"encoding/hex"
	"unicode/utf8"
)

// tool_name.go defines the canonical, protocol-neutral flattening rule for
// namespace-scoped tool identifiers. Protocol codecs, IR lowering, and native
// OpenAI Responses namespace adaptation share this implementation so identical
// (namespace, name, maxBytes) triples always map to the same flat identifier,
// keeping prompt-cache prefixes stable and call/result pairing consistent.

const (
	// DefaultFunctionsNamespace is the implicit Responses function scope whose
	// tools flatten to bare names instead of receiving a "functions__" prefix.
	DefaultFunctionsNamespace = "functions"

	// DefaultToolNameMaxBytes is the default 64-byte identifier ceiling applied
	// when a caller omits a positive maxBytes limit.
	DefaultToolNameMaxBytes = 64

	// DefaultMessagesToolNameMaxBytes is the 128-byte tool identifier ceiling
	// enforced by Anthropic Messages endpoints when Dialect leaves it unset.
	DefaultMessagesToolNameMaxBytes = 128

	// ToolSearchProxyName is the reserved synthetic function name emitted when
	// lowering client tool_search declarations onto function-only upstreams.
	ToolSearchProxyName = "tool_search"

	// CustomToolInputSchemaJSON is the {"input": "..."} wrapper schema attached
	// to lowered freeform custom tools across codecs and conversion passes.
	CustomToolInputSchemaJSON = `{"type":"object","properties":{"input":{"type":"string","description":"The raw input for this tool, passed through verbatim."}},"required":["input"]}`

	// ToolSearchProxySchemaJSON is the JSON Schema parameter object attached to
	// lowered client tool_search proxy functions across codecs and conversion passes.
	ToolSearchProxySchemaJSON = `{"type":"object","properties":{"query":{"type":"string","description":"Search query for tools or connectors to load."},"limit":{"type":"integer","description":"Maximum number of tool groups to return."}},"required":["query"]}`

	// EmptyObjectSchemaJSON is the default JSON Schema object emitted when a
	// cross-protocol function tool omits input parameters.
	EmptyObjectSchemaJSON = `{"type":"object","properties":{}}`

	// DefaultResponseSchemaName supplies a valid schema identifier when a
	// cross-protocol json_schema output format omits an explicit name.
	DefaultResponseSchemaName = "response_schema"

	// RelocatedToolMediaMarker is the synthetic placeholder written inside
	// role="tool" results when media attachments relocate to a following user turn.
	RelocatedToolMediaMarker = "[Tool output media moved to the following user message]"

	// toolNameNamespaceSeparator joins non-default namespaces with child tool
	// names and precedes the deterministic eight-hex truncation digest.
	toolNameNamespaceSeparator = "__"
)

// FlattenNamespaceToolName joins namespace and name with "__" bounded to
// maxBytes bytes. Empty and DefaultFunctionsNamespace ("functions") scopes
// return name unchanged so bare-name sanitization and length caps remain owned
// by each target dialect. Nonpositive maxBytes values default to
// DefaultToolNameMaxBytes.
//
// When the joined "namespace__name" identifier exceeds maxBytes, it appends
// "__" followed by the first eight lowercase hex digits of SHA-256 over the
// full joined string and truncates the prefix on a UTF-8 rune boundary to fit
// within maxBytes. When maxBytes is at most the 10-byte suffix length, it
// returns the trailing maxBytes bytes of the suffix.
func FlattenNamespaceToolName(namespace, name string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultToolNameMaxBytes
	}
	if namespace == "" || namespace == DefaultFunctionsNamespace {
		return name
	}
	full := namespace + toolNameNamespaceSeparator + name
	if len(full) <= maxBytes {
		return full
	}
	// Reserve ten bytes for "__" plus eight SHA-256 hex digits of the full
	// joined name so distinct overlong tools stay deterministic and rune-aligned.
	sum := sha256.Sum256([]byte(full))
	suffix := toolNameNamespaceSeparator + hex.EncodeToString(sum[:4])
	if maxBytes <= len(suffix) {
		return suffix[len(suffix)-maxBytes:]
	}
	prefixBudget := maxBytes - len(suffix)
	cut := 0
	for cut < len(full) {
		_, size := utf8.DecodeRuneInString(full[cut:])
		if cut+size > prefixBudget {
			break
		}
		cut += size
	}
	return full[:cut] + suffix
}

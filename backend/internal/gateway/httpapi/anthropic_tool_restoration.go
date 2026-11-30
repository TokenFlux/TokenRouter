package httpapi

import (
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// anthropic_tool_restoration.go restores client tool names when a request
// stored an outbound alias mapping in Gin context.
// Anthropic OAuth mimicry can substitute tool names during request preparation
// that response output must restore for the client. Output adapters read the
// request's saved mapping and apply scoped Messages restoration only when a
// mapping exists so unaliased responses and thinking signatures pass through
// untouched.

// toolNameRewriteKey identifies the request mapping that response adapters read
// from Gin context to restore client tool names after upstream preparation.
const toolNameRewriteKey = "claude_tool_name_rewrite"

// toolNameRewriteFromContext reads the tool-name mapping saved during request
// preparation from the supplied context store. Nil contexts, missing keys, or
// values of another dynamic type return nil without modifying request state.
func toolNameRewriteFromContext(c interface {
	// Get reads a context value and reports whether its key exists.
	Get(string) (any, bool)
},
) *claude.ToolNameRewrite {
	if c == nil {
		return nil
	}
	raw, ok := c.Get(toolNameRewriteKey)
	if !ok || raw == nil {
		return nil
	}
	rw, _ := raw.(*claude.ToolNameRewrite)
	return rw
}

// ReverseToolNamesIfPresent restores tool_use names in chunk when the request
// context holds a non-nil ToolNameRewrite mapping. Requests without a saved
// mapping return chunk unchanged without running global static substitutions.
func ReverseToolNamesIfPresent(c interface {
	// Get reads a context value and reports whether its key exists.
	Get(string) (any, bool)
}, chunk []byte,
) []byte {
	rw := toolNameRewriteFromContext(c)
	if rw == nil {
		return chunk
	}
	return claude.RestoreToolNamesInMessagesPayload(chunk, rw)
}

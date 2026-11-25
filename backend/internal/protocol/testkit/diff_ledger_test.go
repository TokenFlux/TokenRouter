package testkit

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// diff_ledger_test.go verifies DiffLedger schema validation, D1-through-D14
// category enforcement, mandatory D3 rule or protocol specification citations,
// D12, D13, D14, and stream_flags surface constraints, duplicate detection,
// deterministic sorting, and multi-scope or direction-filtered atomic golden
// merging in diff_ledger.go.
//
// Exercising both positive multi-scope round-trips and negative schema edge
// cases ensures uncategorized or malformed diff entries cannot land in
// testkit/testdata/diff_ledger.json across Stages 1 through 7.

// TestDiffLedgerValidationAndScopedPersistence reproduces multi-scope and
// direction-partitioned golden updates alongside malformed categories, missing
// D3 citations, invalid D12, D13, D14, or stream_flags surfaces, multiline
// summaries, and duplicate tuples. BuildDiffLedger, ValidateDiffLedger,
// AssertDiffLedgerScope, and AssertDiffLedgerScopeDirections must reject
// invalid entries while preserving sibling scopes and unowned directions across
// atomic writes.
func TestDiffLedgerValidationAndScopedPersistence(t *testing.T) {
	require.Len(t, AllDiffCategories(), 14)
	require.True(t, DiffD1.IsValid())
	require.True(t, DiffD10.IsValid())
	require.True(t, DiffD11.IsValid())
	require.True(t, DiffD12.IsValid())
	require.True(t, DiffD13.IsValid())
	require.True(t, DiffD14.IsValid())
	require.False(t, DiffCategory("D15").IsValid())

	stage1Entries := []DiffLedgerEntry{
		{
			Scope:     "stage1_text",
			Category:  DiffD3,
			Route:     "responses_to_messages",
			Client:    protocol.ProtocolOpenAIResponses,
			Upstream:  protocol.ProtocolAnthropicMessages,
			Direction: DiffDirRequest,
			Fixture:   "wire/openai_responses/request/reasoning_summary.json",
			Summary:   "Raises max_tokens above thinking.budget_tokens instead of violating MSG-MAX-TOKENS.",
			Reference: "MSG-MAX-TOKENS",
		},
		{
			Scope:     "stage1_text",
			Category:  DiffD1,
			Route:     "messages_to_responses",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolOpenAIResponses,
			Direction: DiffDirRequest,
			Fixture:   "wire/anthropic_messages/request/tool_result_image.json",
			Summary:   "Retains image block inside function_call_output instead of relocating to trailing user turn.",
		},
		{
			Scope:     "stage1_text",
			Category:  DiffD11,
			Route:     "messages_to_responses",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolOpenAIResponses,
			Direction: DiffDirRequest,
			Fixture:   "corpus/clients/claude-code/2.1.330/lab_text_bare/1.request.json",
			Summary:   "Guards disabled-thinking effort fallback by target model capabilities without summary.",
		},
		{
			Scope:     "stage1_text",
			Category:  DiffD12,
			Route:     "messages_to_chat",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolOpenAIChatCompletions,
			Direction: DiffDirStreamFlags,
			Fixture:   "wire/openai_chat_completions/stream/tool_single.sse",
			Summary:   "Streams input_json_delta frames live as Chat tool_calls arrive instead of buffering until EOF.",
		},
	}

	built := BuildDiffLedger(stage1Entries)
	require.NoError(t, ValidateDiffLedger(built))
	require.Equal(t, 4, built.Summary.Total)
	require.Equal(t, 1, built.Summary.ByCategory[DiffD1])
	require.Equal(t, 1, built.Summary.ByCategory[DiffD3])
	require.Equal(t, 1, built.Summary.ByCategory[DiffD11])
	require.Equal(t, 1, built.Summary.ByCategory[DiffD12])
	// Canonical sort places messages_to_chat before messages_to_responses.
	require.Equal(t, "messages_to_chat", built.Entries[0].Route)

	// Reject unknown categories, missing D3 references, multiline summaries, and duplicates.
	badCat := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage1_text",
		Category:  DiffCategory("D99"),
		Route:     "messages_to_chat",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolOpenAIChatCompletions,
		Direction: DiffDirRequest,
		Fixture:   "wire/anthropic_messages/request/text_basic.json",
		Summary:   "Unknown category.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(badCat), "unknown category")

	missingRef := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage1_text",
		Category:  DiffD3,
		Route:     "messages_to_chat",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolOpenAIChatCompletions,
		Direction: DiffDirRequest,
		Fixture:   "wire/anthropic_messages/request/tool_single.json",
		Summary:   "Emits empty string reasoning_content on tool turns.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(missingRef), "reference must be non-empty")

	multiline := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage1_text",
		Category:  DiffD1,
		Route:     "messages_to_chat",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolOpenAIChatCompletions,
		Direction: DiffDirRequest,
		Fixture:   "wire/anthropic_messages/request/system_roles.json",
		Summary:   "Line one\nLine two",
	}})
	require.ErrorContains(t, ValidateDiffLedger(multiline), "single line")

	dup := BuildDiffLedger([]DiffLedgerEntry{stage1Entries[1], stage1Entries[1]})
	require.ErrorContains(t, ValidateDiffLedger(dup), "duplicate")

	d12OnRequest := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage1_text",
		Category:  DiffD12,
		Route:     "messages_to_chat",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolOpenAIChatCompletions,
		Direction: DiffDirRequest,
		Fixture:   "wire/anthropic_messages/request/text_basic.json",
		Summary:   "D12 must only apply to stream_flags.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(d12OnRequest), "want \"stream_flags\"")

	d2OnFlags := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage1_text",
		Category:  DiffD2,
		Route:     "messages_to_chat",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolOpenAIChatCompletions,
		Direction: DiffDirStreamFlags,
		Fixture:   "wire/openai_chat_completions/stream/text_basic.sse",
		Summary:   "stream_flags must only use D3 or D12.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(d2OnFlags), "want D3 or D12")

	d13OnStream := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage3_gemini",
		Category:  DiffD13,
		Route:     "messages_to_gemini",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolGeminiGenerateContent,
		Direction: DiffDirStream,
		Fixture:   "wire/gemini_generate_content/stream/text_basic.sse",
		Summary:   "D13 must only apply to request.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(d13OnStream), "want \"request\"")

	d14OnStream := BuildDiffLedger([]DiffLedgerEntry{{
		Scope:     "stage4_antigravity",
		Category:  DiffD14,
		Route:     "antigravity_messages_claude",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolGeminiGenerateContent,
		Direction: DiffDirStream,
		Fixture:   "wire/gemini_generate_content/stream/text_basic.sse",
		Summary:   "D14 must only apply to request.",
	}})
	require.ErrorContains(t, ValidateDiffLedger(d14OnStream), "want \"request\"")

	// Verify multi-scope persistence and read-only verification across Stages 1, 3, and 4.
	tmpDir := t.TempDir()
	stage3Entries := []DiffLedgerEntry{
		{
			Scope:     "stage3_gemini",
			Category:  DiffD6,
			Route:     "messages_to_gemini",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolGeminiGenerateContent,
			Direction: DiffDirStream,
			Fixture:   "wire/gemini_generate_content/stream/reasoning_summary.sse",
			Summary:   "Seals Gemini thoughtSignature inside trc1:gemini carrier envelope.",
		},
		{
			Scope:     "stage3_gemini",
			Category:  DiffD13,
			Route:     "messages_to_gemini",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolGeminiGenerateContent,
			Direction: DiffDirRequest,
			Fixture:   "corpus/clients/claude-code/2.1.330/lab_text/1.request.json",
			Summary:   "Strips client-only x-anthropic-billing-header telemetry text with client_marker_dropped.",
		},
	}
	stage4ReqEntries := []DiffLedgerEntry{{
		Scope:     "stage4_antigravity",
		Category:  DiffD14,
		Route:     "antigravity_messages_claude",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolGeminiGenerateContent,
		Direction: DiffDirRequest,
		Fixture:   "probe/anthropic_messages/call_memory_json_and_empty_results",
		Summary:   "Adopts Antigravity Option A single-hop v1internal conversion rules.",
	}}
	stage4StreamAndToolEntries := []DiffLedgerEntry{
		{
			Scope:     "stage4_antigravity",
			Category:  DiffD6,
			Route:     "antigravity_messages_claude",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolGeminiGenerateContent,
			Direction: DiffDirStream,
			Fixture:   "wire/gemini_generate_content/stream/reasoning_summary.sse",
			Summary:   "Seals Antigravity Claude thoughtSignature inside trc1:antigravity_claude carrier.",
		},
		{
			Scope:     "stage4_antigravity",
			Category:  DiffD8,
			Route:     "antigravity_messages_claude",
			Client:    protocol.ProtocolAnthropicMessages,
			Upstream:  protocol.ProtocolGeminiGenerateContent,
			Direction: DiffDirToolNames,
			Fixture:   "synthetic/messages/gemini_digit_prefix_and_overlong_tool_names.json",
			Summary:   "Sanitizes digit-prefixed tool name while restoring identical client tool identity.",
		},
	}

	t.Setenv(GoldenUpdateEnv, "1")
	AssertDiffLedgerScope(t, tmpDir, "stage1_text", stage1Entries)
	AssertDiffLedgerScope(t, tmpDir, "stage3_gemini", stage3Entries)
	AssertDiffLedgerScopeDirections(t, tmpDir, "stage4_antigravity", []string{DiffDirRequest}, stage4ReqEntries)
	AssertDiffLedgerScopeDirections(t, tmpDir, "stage4_antigravity", []string{DiffDirStream, DiffDirStreamFlags, DiffDirToolNames}, stage4StreamAndToolEntries)

	t.Setenv(GoldenUpdateEnv, "")
	AssertDiffLedgerScope(t, tmpDir, "stage1_text", stage1Entries)
	AssertDiffLedgerScope(t, tmpDir, "stage3_gemini", stage3Entries)
	AssertDiffLedgerScopeDirections(t, tmpDir, "stage4_antigravity", []string{DiffDirRequest}, stage4ReqEntries)
	AssertDiffLedgerScopeDirections(t, tmpDir, "stage4_antigravity", []string{DiffDirStream, DiffDirStreamFlags, DiffDirToolNames}, stage4StreamAndToolEntries)
	AssertDiffLedgerScope(t, tmpDir, "stage4_antigravity", append(append([]DiffLedgerEntry(nil), stage4ReqEntries...), stage4StreamAndToolEntries...))

	embedded, err := ReadEmbeddedDiffLedger()
	require.NoError(t, err)
	require.Greater(t, embedded.Summary.Total, 0)
}

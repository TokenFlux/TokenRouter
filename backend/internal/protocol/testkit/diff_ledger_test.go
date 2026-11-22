package testkit

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// diff_ledger_test.go verifies DiffLedger schema validation, D1-through-D10
// category enforcement, mandatory D3 rule or protocol specification citations,
// duplicate detection, deterministic sorting, and multi-scope atomic golden
// merging in diff_ledger.go.
//
// Exercising both positive multi-scope round-trips and negative schema edge
// cases ensures uncategorized or malformed diff entries cannot land in
// testkit/testdata/diff_ledger.json across Stages 1 through 7.

// TestDiffLedgerValidationAndScopedPersistence reproduces multi-scope golden
// updates alongside malformed categories, missing D3 citations, multiline
// summaries, and duplicate tuples. BuildDiffLedger, ValidateDiffLedger, and
// AssertDiffLedgerScope must reject invalid entries while preserving sibling
// stage scopes across atomic writes.
func TestDiffLedgerValidationAndScopedPersistence(t *testing.T) {
	require.Len(t, AllDiffCategories(), 10)
	require.True(t, DiffD1.IsValid())
	require.True(t, DiffD10.IsValid())
	require.False(t, DiffCategory("D11").IsValid())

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
	}

	built := BuildDiffLedger(stage1Entries)
	require.NoError(t, ValidateDiffLedger(built))
	require.Equal(t, 2, built.Summary.Total)
	require.Equal(t, 1, built.Summary.ByCategory[DiffD1])
	require.Equal(t, 1, built.Summary.ByCategory[DiffD3])
	// Canonical sort places messages_to_responses before responses_to_messages.
	require.Equal(t, "messages_to_responses", built.Entries[0].Route)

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

	// Verify multi-scope persistence and read-only verification.
	tmpDir := t.TempDir()
	stage3Entries := []DiffLedgerEntry{{
		Scope:     "stage3_gemini",
		Category:  DiffD6,
		Route:     "messages_to_gemini",
		Client:    protocol.ProtocolAnthropicMessages,
		Upstream:  protocol.ProtocolGeminiGenerateContent,
		Direction: DiffDirStream,
		Fixture:   "wire/gemini_generate_content/stream/reasoning_summary.sse",
		Summary:   "Seals Gemini thoughtSignature inside trc1:gemini carrier envelope.",
	}}

	t.Setenv(GoldenUpdateEnv, "1")
	AssertDiffLedgerScope(t, tmpDir, "stage1_text", stage1Entries)
	AssertDiffLedgerScope(t, tmpDir, "stage3_gemini", stage3Entries)

	t.Setenv(GoldenUpdateEnv, "")
	AssertDiffLedgerScope(t, tmpDir, "stage1_text", stage1Entries)
	AssertDiffLedgerScope(t, tmpDir, "stage3_gemini", stage3Entries)

	embedded, err := ReadEmbeddedDiffLedger()
	require.NoError(t, err)
	require.Greater(t, embedded.Summary.Total, 0)
}

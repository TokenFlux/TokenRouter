package testkit

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// fakeStreamConverter simulates either clean abnormal error emission or a
// legacy panic on Close so RunTruncatedStreams can be verified under both cases.
type fakeStreamConverter struct {
	panicOnCut int // frame count that triggers a simulated panic on Close, or -1
	seen       int // frames written so far
}

// fakeConverter implements Converter over fakeStreamConverter instances to test
// normal stream execution and S7 truncation runners.
type fakeConverter struct {
	panicOnCut int // forwarded to constructed fakeStreamConverter instances
}

// Write records one upstream frame and emits a synthetic Chat delta chunk on
// the first write. Subsequent writes increment s.seen and return nil slices
// with a nil error.
func (s *fakeStreamConverter) Write(_ sse.Frame) ([]sse.Frame, []ir.Loss, error) {
	s.seen++
	if s.seen == 1 {
		chunk := sse.Frame{Data: []byte(`{"id":"chat_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`)}
		return []sse.Frame{chunk}, nil, nil
	}
	return nil, nil, nil
}

// Close panics when s.panicOnCut matches s.seen so RunTruncatedStreams can
// verify panic recovery. Otherwise it emits a Chat error frame with [DONE]
// when cause is non-nil, or finish_reason stop with [DONE] at normal EOF.
func (s *fakeStreamConverter) Close(cause error) ([]sse.Frame, []ir.Loss, error) {
	if s.panicOnCut >= 0 && s.seen == s.panicOnCut {
		panic("legacy nil pointer on truncated stream")
	}
	if cause != nil {
		return []sse.Frame{
			{Data: []byte(`{"error":{"message":"upstream dropped","type":"server_error"}}`)},
			{Data: []byte("[DONE]"), Terminal: true},
		}, nil, nil
	}
	return []sse.Frame{
		{Data: []byte(`{"id":"chat_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)},
		{Data: []byte("[DONE]"), Terminal: true},
	}, nil, nil
}

// ConvertRequest returns clientBody unchanged inside a ConvertedRequest for harness testing.
func (f fakeConverter) ConvertRequest(_ ConvertRoute, clientBody []byte) (ConvertedRequest, error) {
	return ConvertedRequest{Body: clientBody}, nil
}

// ConvertResponse returns upstreamBody unchanged inside a ConvertedResponse for harness testing.
func (f fakeConverter) ConvertResponse(_ ConvertRoute, _ ConvertedRequest, upstreamBody []byte) (ConvertedResponse, error) {
	return ConvertedResponse{Body: upstreamBody}, nil
}

// NewStream returns a fresh fakeStreamConverter configured with f.panicOnCut.
func (f fakeConverter) NewStream(_ ConvertRoute, _ ConvertedRequest) (StreamConverter, error) {
	return &fakeStreamConverter{panicOnCut: f.panicOnCut}, nil
}

// TestRunStreamAndTruncatedStreams drives normal stream completion and S7
// prefix truncation across clean and panicking converters. Clean truncations
// must pass AllowAbnormal grammar validation, while panics must be captured in
// TruncationStep.Panicked without crashing the test process.
func TestRunStreamAndTruncatedStreams(t *testing.T) {
	route := ConvertRoute{
		Client:   protocol.ProtocolOpenAIChatCompletions,
		Upstream: protocol.ProtocolAnthropicMessages,
	}
	upstreamFrames := []sse.Frame{
		{Event: "message_start", Data: []byte(`{"type":"message_start"}`)},
		{Event: "content_block_delta", Data: []byte(`{"type":"content_block_delta"}`)},
		{Event: "message_stop", Data: []byte(`{"type":"message_stop"}`)},
	}

	cleanConv := fakeConverter{panicOnCut: -1}
	sc, err := cleanConv.NewStream(route, ConvertedRequest{})
	require.NoError(t, err)
	normalRes, err := RunStream(sc, upstreamFrames, nil)
	require.NoError(t, err)
	require.Empty(t, ValidateChatStream(normalRes.Frames, GrammarOptions{}))

	steps := RunTruncatedStreams(cleanConv, route, ConvertedRequest{}, upstreamFrames, errors.New("cut"))
	require.Len(t, steps, 3)
	for _, st := range steps {
		require.False(t, st.Panicked)
		require.NoError(t, st.Err)
		require.Empty(t, st.GrammarViolations)
	}

	panicConv := fakeConverter{panicOnCut: 1}
	panicSteps := RunTruncatedStreams(panicConv, route, ConvertedRequest{}, upstreamFrames, errors.New("cut"))
	require.False(t, panicSteps[0].Panicked)
	require.True(t, panicSteps[1].Panicked)
	require.Contains(t, panicSteps[1].PanicDetail, "legacy nil pointer")
}

// TestValidateLegacyBaseline verifies schema version checks, cell uniqueness,
// summary arithmetic, and single-line failure reason enforcement. Valid pass,
// fail, and skip records must succeed, while missing or multiline failure
// reasons and extraneous failure fields on passing or skipped cells must fail.
func TestValidateLegacyBaseline(t *testing.T) {
	valid := LegacyBaseline{
		Version: 1,
		Summary: LegacyBaselineSummary{Total: 3, Passed: 1, Failed: 1, Skipped: 1},
		Entries: []LegacyBaselineEntry{
			{
				Route:    "messages_to_responses",
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIResponses,
				Scenario: "text_basic",
				Law:      "Q3",
				Status:   BaselineStatusPass,
			},
			{
				Route:      "messages_to_responses",
				Client:     protocol.ProtocolAnthropicMessages,
				Upstream:   protocol.ProtocolOpenAIResponses,
				Scenario:   "text_basic",
				Law:        "S7",
				Status:     BaselineStatusFail,
				Rules:      []string{"dangling_block_before_error"},
				FailedCuts: []int{3},
				Reason:     "ReadMessagesStreaming emits error on truncation before closing the open content block.",
			},
			{
				Route:    "messages_to_gemini",
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Scenario: "tools_custom",
				Law:      "Q3",
				Status:   BaselineStatusSkip,
			},
		},
	}
	require.NoError(t, ValidateLegacyBaseline(valid))

	badVersion := valid
	badVersion.Version = 2
	require.ErrorContains(t, ValidateLegacyBaseline(badVersion), "version")

	missingKey := valid
	missingKey.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	missingKey.Entries[0].Scenario = ""
	require.ErrorContains(t, ValidateLegacyBaseline(missingKey), "empty key")

	dupCell := valid
	dupCell.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	dupCell.Entries[2] = dupCell.Entries[0]
	require.ErrorContains(t, ValidateLegacyBaseline(dupCell), "duplicate baseline cell")

	missingReason := valid
	missingReason.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	missingReason.Entries[1].Reason = "   "
	require.ErrorContains(t, ValidateLegacyBaseline(missingReason), "missing a required reason")

	multilineReason := valid
	multilineReason.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	multilineReason.Entries[1].Reason = "line one\nline two"
	require.ErrorContains(t, ValidateLegacyBaseline(multilineReason), "single line")

	missingRules := valid
	missingRules.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	missingRules.Entries[1].Rules = nil
	require.ErrorContains(t, ValidateLegacyBaseline(missingRules), "at least one violated rule")

	passWithReason := valid
	passWithReason.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	passWithReason.Entries[0].Reason = "unexpected explanation"
	require.ErrorContains(t, ValidateLegacyBaseline(passWithReason), "must omit reason")

	skipWithRules := valid
	skipWithRules.Entries = append([]LegacyBaselineEntry(nil), valid.Entries...)
	skipWithRules.Entries[2].Rules = []string{"MSG-THINKING"}
	require.ErrorContains(t, ValidateLegacyBaseline(skipWithRules), "must omit reason, rules, and failed_cuts")

	badSummary := valid
	badSummary.Summary.Failed = 99
	require.ErrorContains(t, ValidateLegacyBaseline(badSummary), "summary")
}

// TestAssertLegacyBaselineWriteAndVerify writes a LegacyBaseline snapshot into
// a temporary directory under TOKENROUTER_UPDATE_GOLDEN=1, verifies both
// matching and diverging snapshots in read mode, and checks the embedded
// testdata/legacy_baseline.json snapshot. Matching snapshots must pass while
// status or reason changes must fail the supplied testing.TB.
func TestAssertLegacyBaselineWriteAndVerify(t *testing.T) {
	dir := t.TempDir()
	sample := LegacyBaseline{
		Version: 1,
		Summary: LegacyBaselineSummary{Total: 2, Passed: 1, Failed: 1, Skipped: 0},
		Entries: []LegacyBaselineEntry{
			{
				Route:    "chat_to_responses",
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolOpenAIResponses,
				Scenario: "text_basic",
				Law:      "Q3",
				Status:   BaselineStatusPass,
			},
			{
				Route:    "responses_to_chat",
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolOpenAIChatCompletions,
				Scenario: "refusal",
				Law:      "Q3",
				Status:   BaselineStatusFail,
				Rules:    []string{"CHAT-ASSISTANT-BODY"},
				Reason:   "ResponsesToChatCompletionsRequestWithMapping ignores assistant refusal parts.",
			},
		},
	}

	t.Setenv(GoldenUpdateEnv, "1")
	AssertLegacyBaseline(t, dir, sample)

	t.Setenv(GoldenUpdateEnv, "")
	AssertLegacyBaseline(t, dir, sample)

	diverged := sample
	diverged.Summary = LegacyBaselineSummary{Total: 2, Passed: 2, Failed: 0, Skipped: 0}
	diverged.Entries = append([]LegacyBaselineEntry(nil), sample.Entries...)
	diverged.Entries[1] = LegacyBaselineEntry{
		Route:    "responses_to_chat",
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIChatCompletions,
		Scenario: "refusal",
		Law:      "Q3",
		Status:   BaselineStatusPass,
	}
	failed, msg := runRecordingTB(t, func(tb testing.TB) {
		AssertLegacyBaseline(tb, dir, diverged)
	})
	require.True(t, failed)
	require.Contains(t, msg, LegacyBaselineFile)
	require.Contains(t, msg, GoldenUpdateEnv)

	embedded, err := ReadEmbeddedLegacyBaseline()
	require.NoError(t, err)
	require.Equal(t, 693, embedded.Summary.Total)
}

// TestAssertLegacyGatewayBaselinePreservesSections reproduces sequential golden
// updates across pure matrix, gateway_routes, and client_lab sections against
// one shared legacy_baseline.json file. It verifies that each writer preserves
// sibling sections and that read mode rejects divergences in any section independently.
func TestAssertLegacyGatewayBaselinePreservesSections(t *testing.T) {
	dir := t.TempDir()
	matrix := LegacyBaseline{
		Version: 1,
		Summary: LegacyBaselineSummary{Total: 1, Passed: 1},
		Entries: []LegacyBaselineEntry{{
			Route:    "chat_to_responses",
			Client:   protocol.ProtocolOpenAIChatCompletions,
			Upstream: protocol.ProtocolOpenAIResponses,
			Scenario: "text_basic",
			Law:      "Q3",
			Status:   BaselineStatusPass,
		}},
	}
	gateway := LegacyGatewayBaseline{
		Summary: LegacyBaselineSummary{Total: 2, Passed: 1, Failed: 1},
		Entries: []LegacyBaselineEntry{
			{
				Route:    "messages_via_openai",
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIResponses,
				Scenario: "text_basic",
				Law:      "T5_STREAM",
				Status:   BaselineStatusPass,
			},
			{
				Route:    "messages_via_anthropic",
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolAnthropicMessages,
				Scenario: "reasoning_carrier_native",
				Law:      "T5_STREAM",
				Status:   BaselineStatusFail,
				Rules:    []string{"unstripped_trc1_carrier"},
				Reason:   "Legacy native passthrough forwards trc1: replay carrier envelopes without unwrapping or stripping.",
			},
		},
	}
	clientLab := LegacyClientLabBaseline{
		Summary: LegacyBaselineSummary{Total: 2, Passed: 1, Failed: 1},
		Entries: []LegacyBaselineEntry{
			{
				Route:    "codex_via_openai",
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolOpenAIResponses,
				Scenario: "lab_text",
				Law:      "T6_CLIENT",
				Status:   BaselineStatusPass,
			},
			{
				Route:    "codex_via_gemini",
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Scenario: "lab_tool",
				Law:      "T6_CLIENT",
				Status:   BaselineStatusFail,
				Rules:    []string{"GEM-SCHEMA"},
				Reason:   "Legacy Responses-to-Gemini request conversion leaves unsupported schema keywords inside FunctionDeclaration.parameters.",
			},
		},
	}

	t.Setenv(GoldenUpdateEnv, "1")
	AssertLegacyBaseline(t, dir, matrix)
	AssertLegacyGatewayBaseline(t, dir, gateway)
	AssertLegacyClientLabBaseline(t, dir, clientLab)
	// Re-running pure matrix and gateway updates must keep client_lab intact.
	AssertLegacyBaseline(t, dir, matrix)
	AssertLegacyGatewayBaseline(t, dir, gateway)

	t.Setenv(GoldenUpdateEnv, "")
	AssertLegacyBaseline(t, dir, matrix)
	AssertLegacyGatewayBaseline(t, dir, gateway)
	AssertLegacyClientLabBaseline(t, dir, clientLab)

	badGateway := gateway
	badGateway.Summary = LegacyBaselineSummary{Total: 2, Passed: 2, Failed: 0}
	badGateway.Entries = append([]LegacyBaselineEntry(nil), gateway.Entries...)
	badGateway.Entries[1] = LegacyBaselineEntry{
		Route:    "messages_via_anthropic",
		Client:   protocol.ProtocolAnthropicMessages,
		Upstream: protocol.ProtocolAnthropicMessages,
		Scenario: "reasoning_carrier_native",
		Law:      "T5_STREAM",
		Status:   BaselineStatusPass,
	}
	failed, msg := runRecordingTB(t, func(tb testing.TB) {
		AssertLegacyGatewayBaseline(tb, dir, badGateway)
	})
	require.True(t, failed)
	require.Contains(t, msg, LegacyBaselineFile)

	badClientLab := clientLab
	badClientLab.Summary = LegacyBaselineSummary{Total: 2, Passed: 2, Failed: 0}
	badClientLab.Entries = append([]LegacyBaselineEntry(nil), clientLab.Entries...)
	badClientLab.Entries[1] = LegacyBaselineEntry{
		Route:    "codex_via_gemini",
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolGeminiGenerateContent,
		Scenario: "lab_tool",
		Law:      "T6_CLIENT",
		Status:   BaselineStatusPass,
	}
	failedCL, msgCL := runRecordingTB(t, func(tb testing.TB) {
		AssertLegacyClientLabBaseline(tb, dir, badClientLab)
	})
	require.True(t, failedCL)
	require.Contains(t, msgCL, LegacyBaselineFile)
}

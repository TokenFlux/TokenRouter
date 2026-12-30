package convert

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// compact_test.go exercises a summary, the subsequent replay and their loss
// boundaries using actual compaction output as the next input.

func TestCompactRoundTrip(t *testing.T) {
	turn, err := CompactRequest([]byte(`{"input":"history","model":"art","future":9007199254740993,"tools":[{"type":"function","name":"a"}]}`), "summarize")
	require.NoError(t, err)
	require.Equal(t, "history", gjson.GetBytes(turn, "input.0.content.0.text").String())
	require.Equal(t, "summarize", gjson.GetBytes(turn, "input.1.content.0.text").String())
	require.Equal(t, "none", gjson.GetBytes(turn, "tool_choice").String())
	require.Equal(t, "9007199254740993", gjson.GetBytes(turn, "future").Raw)
	out, losses, err := CompactResponse([]byte(`{"model":"art","future":9007199254740993,"output":[{"type":"reasoning","encrypted_content":"old"},{"type":"message","content":[{"type":"output_text","text":"first"}]},{"type":"reasoning","encrypted_content":"last"},{"type":"message","content":[{"type":"output_text","text":"second"}]}],"usage":{"input_tokens":7,"output_tokens":1}}`), func() string { return "ab-c" })
	require.NoError(t, err)
	require.Equal(t, []ir.Loss{{Kind: ir.LossReplayTokenDropped, Path: "parts[0].reasoning.token"}}, losses)
	require.Equal(t, "cmp_abc", gjson.GetBytes(out, "output.0.id").String())
	require.Equal(t, "9007199254740993", gjson.GetBytes(out, "future").Raw)
	require.EqualValues(t, 7, gjson.GetBytes(out, "usage.input_tokens").Int())
	next, err := CompactReplay([]byte(`{"input":[{"type":"future","v":9007199254740993},` + gjson.GetBytes(out, "output.0").Raw + `,{"type":"message","role":"user","content":"next"}]}`))
	require.NoError(t, err)
	require.Equal(t, "9007199254740993", gjson.GetBytes(next, "input.0.v").Raw)
	require.Equal(t, "last", gjson.GetBytes(next, "input.1.encrypted_content").String())
	require.Equal(t, "<conversation_summary>\nfirst\nsecond\n</conversation_summary>", gjson.GetBytes(next, "input.2.content.0.text").String())
	require.Equal(t, "next", gjson.GetBytes(next, "input.3.content").String())
	again, err := CompactReplay(next)
	require.NoError(t, err)
	require.Equal(t, next, again)
}

// TestCompactStrictReasoning keeps the compact contract independent of
// standalone search's handling of irrelevant output items.
func TestCompactStrictReasoning(t *testing.T) {
	_, _, err := CompactResponse([]byte(`{"output":[{"type":"reasoning","content":"visible","encrypted_content":"token"}]}`), func() string { return "1" })
	require.Error(t, err)
	_, err = CompactReplay([]byte(`{"input":[{"type":"compaction","encrypted_content":"token","summary":"text"}]}`))
	require.Error(t, err)
}

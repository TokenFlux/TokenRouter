package convert

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestPrepareOpenAIWSHTTPBridgeBodyStripsWSFields converts a WS request
// carrying transport controls and a large integer. Conversion removes type,
// generate and continuation, forces streaming, retains model/input and exact
// integer bytes, and rejects trailing JSON.
func TestPrepareOpenAIWSHTTPBridgeBodyStripsWSFields(t *testing.T) {
	body, err := ResponsesHTTPBody([]byte(`{"type":"response.create","generate":true,"model":"gpt-5","stream":false,"previous_response_id":"resp_prev","input":"hi","sequence":900719925474099312345}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "type").Exists())
	require.False(t, gjson.GetBytes(body, "generate").Exists())
	require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
	require.Equal(t, "gpt-5", gjson.GetBytes(body, "model").String())
	require.True(t, gjson.GetBytes(body, "stream").Bool())
	require.Equal(t, "hi", gjson.GetBytes(body, "input").String())
	require.Equal(t, "900719925474099312345", gjson.GetBytes(body, "sequence").Raw)
	_, err = ResponsesHTTPBody([]byte(`{"type":"response.create"}{"trailing":true}`))
	require.Error(t, err)
}

// TestBridgeUnknownModelReasoning keeps explicit control fields independent of provider policy.
func TestBridgeUnknownModelReasoning(t *testing.T) {
	payload := []byte(`{"type":"response.create","model":"company-coding-model","reasoning":{"effort":"none"},"input":"hi"}`)
	body, err := ResponsesHTTPBody(payload)
	require.NoError(t, err)
	require.Equal(t, "none", gjson.GetBytes(body, "reasoning.effort").String())
}

// TestSessionToolsOwnTheDeclarationBytes keeps the session independent
// from the lifetime of the incoming frame. Only explicit maps restore tools.
func TestSessionToolsOwnTheDeclarationBytes(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","name":"f","future":9007199254740993}]}`)
	captured := ResponsesSessionTools(body, nil)
	require.NotNil(t, captured)
	clear(body)
	require.Len(t, captured.LoweredTools, 1)
	require.Equal(t, `{"type":"function","name":"f","future":9007199254740993}`, string(captured.LoweredTools[0]))
	require.False(t, HasResponsesToolAdaptation(captured, nil))
	require.Same(t, captured, ResponsesSessionTools(nil, captured))
	for _, raw := range []string{`{}`, `{"tools":null}`, `{"tools":[]}`} {
		require.Nil(t, ResponsesSessionTools([]byte(raw), nil))
	}
}

package deepseek

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// alpha_search_test.go verifies DeepSeek Codex Alpha Search endpoint URL
// building, operation counting from usage.server_tool_use and request commands,
// and buffered execution.

// TestAlphaSearchEndpointURL verifies bare-root, versioned-relay, and
// already-suffixed DeepSeek Alpha Search URLs.
func TestAlphaSearchEndpointURL(t *testing.T) {
	require.Equal(t, "https://api.deepseek.com/alpha/search", AlphaSearchEndpointURL("https://api.deepseek.com"))
	require.Equal(t, "https://api.deepseek.com/alpha/search", AlphaSearchEndpointURL("https://api.deepseek.com/"))
	require.Equal(t, "https://relay.example.com/v1/alpha/search", AlphaSearchEndpointURL("https://relay.example.com/v1"))
	require.Equal(t, "https://api.deepseek.com/alpha/search", AlphaSearchEndpointURL("https://api.deepseek.com/alpha/search"))
}

// TestCountAlphaSearchOperations checks precedence of usage.server_tool_use
// over command correlation and verifies zero billing on empty responses.
func TestCountAlphaSearchOperations(t *testing.T) {
	reqBody := []byte(`{"model":"deepseek-chat","commands":{"search_query":[{"q":"golang"}],"open":[{"id":"1"}],"find":[{"pattern":"x"}]}}`)

	// Explicit usage.server_tool_use takes precedence and sums tool_image_search into search calls.
	searchCalls, fetchCalls := CountAlphaSearchOperations(reqBody, []byte(`{"results":[{"title":"A"}],"usage":{"server_tool_use":{"tool_search":2,"tool_image_search":1,"tool_fetch":4}}}`))
	require.Equal(t, 3, searchCalls)
	require.Equal(t, 4, fetchCalls)

	// Without usage metadata, commands correlate with non-empty results/output.
	searchCalls, fetchCalls = CountAlphaSearchOperations(reqBody, []byte(`{"results":[{"title":"A"}],"output":"page body"}`))
	require.Equal(t, 1, searchCalls)
	require.Equal(t, 2, fetchCalls)

	// Empty results and empty output bill zero operations.
	searchCalls, fetchCalls = CountAlphaSearchOperations(reqBody, []byte(`{"results":[],"output":""}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 0, fetchCalls)
}

// TestAlphaSearchExecutorExecute verifies model preservation and sub-operation
// counting when forwarding a DeepSeek Alpha Search response.
func TestAlphaSearchExecutorExecute(t *testing.T) {
	sink := &recordingToolSink{}
	target := &ToolTarget{
		ProviderID: 9,
		URL:        "https://api.deepseek.com/alpha/search",
		Token:      "sk-deepseek",
		Do: func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(`{"results":[{"title":"Doc"}],"output":"markdown","usage":{"server_tool_use":{"tool_search":2,"tool_fetch":1}}}`)),
			}, nil
		},
	}
	result, err := (AlphaSearchExecutor{}).Execute(
		context.Background(),
		target,
		[]byte(`{"model":"deepseek-chat","commands":{"search_query":[{"q":"a"}]}}`),
		"deepseek-chat",
		"deepseek-reasoner",
		sink,
	)
	require.NoError(t, err)
	require.True(t, result.Served)
	require.Equal(t, "deepseek-chat", result.Model)
	require.Equal(t, "deepseek-reasoner", result.UpstreamModel)
	require.Equal(t, 2, result.SearchCount)
	require.Equal(t, 1, result.FetchCount)
	require.True(t, sink.begun)
}

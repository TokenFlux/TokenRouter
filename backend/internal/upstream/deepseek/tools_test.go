package deepseek

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// tools_test.go checks DeepSeek standalone Search and Fetch request validation,
// billable operation counting, HTTP error classification, endpoint URL
// construction, and buffered executor delivery semantics.

// recordingToolSink captures buffered output emitted by ToolExecutor and
// AlphaSearchExecutor during unit tests.
type recordingToolSink struct {
	head   upstream.OutputHead
	chunks [][]byte
	begun  bool
}

// Begin records the response head written to the test sink.
func (s *recordingToolSink) Begin(head upstream.OutputHead) error {
	s.head = head
	s.begun = true
	return nil
}

// Emit appends one semantic output event payload to the test sink.
func (s *recordingToolSink) Emit(event upstream.OutputEvent) error {
	s.chunks = append(s.chunks, append([]byte(nil), event.Data...))
	return nil
}

// Flush satisfies upstream.OutputSink as a no-op for buffered tool responses.
func (s *recordingToolSink) Flush() {}

// TestValidateToolRequest verifies required query and url validation alongside
// malformed JSON rejection for standalone Search and Fetch payloads.
func TestValidateToolRequest(t *testing.T) {
	query, err := ValidateToolRequest(ToolSearch, []byte(`{"query":"deepseek search api","count":5}`))
	require.NoError(t, err)
	require.Equal(t, "deepseek search api", query)

	targetURL, err := ValidateToolRequest(ToolFetch, []byte(`{"url":"https://api-docs.deepseek.com/"}`))
	require.NoError(t, err)
	require.Equal(t, "https://api-docs.deepseek.com/", targetURL)

	_, err = ValidateToolRequest(ToolSearch, []byte(`{"query":"   "}`))
	require.ErrorContains(t, err, "query is required")

	_, err = ValidateToolRequest(ToolFetch, []byte(`{"query":"wrong field"}`))
	require.ErrorContains(t, err, "url is required")

	_, err = ValidateToolRequest(ToolSearch, []byte(`not-json`))
	require.Error(t, err)
}

// TestCountToolBillableOperations checks DeepSeek's published billability rules
// so empty Search results or empty Fetch content yield zero billable calls.
func TestCountToolBillableOperations(t *testing.T) {
	searchCalls, fetchCalls := CountToolBillableOperations(ToolSearch, []byte(`{"results":[{"title":"Docs","url":"https://api-docs.deepseek.com"}]}`))
	require.Equal(t, 1, searchCalls)
	require.Equal(t, 0, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolSearch, []byte(`{"results":[]}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 0, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolFetch, []byte(`{"title":"Docs","content":"# Hello"}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 1, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolFetch, []byte(`{"title":"Empty","content":"   "}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 0, fetchCalls)
}

// TestClassifyToolHTTPError verifies terminal client/target statuses, 402
// balance cooldowns, 429 tool-only failover without model cooldown, and
// provider health tracking on 401/5xx statuses.
func TestClassifyToolHTTPError(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusRequestEntityTooLarge} {
		decision := ClassifyToolHTTPError(status)
		require.False(t, decision.Failover)
		require.False(t, decision.RecordHealth)
		require.False(t, decision.BalanceCooldown)
	}

	payDecision := ClassifyToolHTTPError(http.StatusPaymentRequired)
	require.True(t, payDecision.Failover)
	require.True(t, payDecision.BalanceCooldown)
	require.True(t, payDecision.RecordHealth)

	rateDecision := ClassifyToolHTTPError(http.StatusTooManyRequests)
	require.True(t, rateDecision.Failover)
	require.True(t, rateDecision.SkipModelCooldown)
	require.False(t, rateDecision.RecordHealth)

	authDecision := ClassifyToolHTTPError(http.StatusUnauthorized)
	require.True(t, authDecision.Failover)
	require.True(t, authDecision.RecordHealth)

	serverDecision := ClassifyToolHTTPError(http.StatusServiceUnavailable)
	require.True(t, serverDecision.Failover)
	require.True(t, serverDecision.RecordHealth)
}

// TestToolEndpointURL verifies canonical Search and Fetch path resolution across
// bare DeepSeek roots and versioned relay bases.
func TestToolEndpointURL(t *testing.T) {
	require.Equal(t, "https://api.deepseek.com/v1/tools/search", ToolEndpointURL("https://api.deepseek.com", ToolSearch))
	require.Equal(t, "https://api.deepseek.com/v1/tools/fetch", ToolEndpointURL("https://api.deepseek.com/", ToolFetch))
	require.Equal(t, "https://relay.example.com/v1/tools/search", ToolEndpointURL("https://relay.example.com/v1", ToolSearch))
}

// TestToolExecutorExecute verifies successful buffered delivery with billable
// counts and non-2xx HTTPError extraction without committing client output.
func TestToolExecutorExecute(t *testing.T) {
	t.Run("serves billable search response", func(t *testing.T) {
		sink := &recordingToolSink{}
		var capturedAuth string
		target := &ToolTarget{
			ProviderID: 7,
			URL:        "https://api.deepseek.com/v1/tools/search",
			Token:      "sk-test",
			Do: func(req *http.Request) (*http.Response, error) {
				capturedAuth = req.Header.Get("Authorization")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-123"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"results":[{"title":"Result"}]}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolSearch, target, []byte(`{"query":"hello"}`), sink)
		require.NoError(t, err)
		require.Equal(t, "Bearer sk-test", capturedAuth)
		require.True(t, result.Served)
		require.Equal(t, 1, result.SearchCount)
		require.Equal(t, 0, result.FetchCount)
		require.Equal(t, ToolModelSearch, result.Model)
		require.Equal(t, "req-123", result.RequestID)
		require.True(t, sink.begun)
		require.Equal(t, http.StatusOK, sink.head.Status)
		require.Len(t, sink.chunks, 1)
	})

	t.Run("returns HTTPError without writing sink on upstream error", func(t *testing.T) {
		sink := &recordingToolSink{}
		target := &ToolTarget{
			ProviderID: 7,
			URL:        "https://api.deepseek.com/v1/tools/fetch",
			Token:      "sk-test",
			Do: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"target site blocked"}}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolFetch, target, []byte(`{"url":"https://blocked.example"}`), sink)
		require.Error(t, err)
		require.False(t, result.Served)
		require.False(t, sink.begun)
		var httpErr *HTTPError
		require.ErrorAs(t, err, &httpErr)
		require.Equal(t, http.StatusForbidden, httpErr.Status)
	})
}

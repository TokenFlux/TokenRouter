package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// embeddingsTestSink records synchronous response headers and bytes for
// embedding assertions.
type embeddingsTestSink struct {
	head upstream.OutputHead // captured synchronous response head
	body bytes.Buffer        // captured response event bytes
}

// embeddingsTestBody counts closure of the original acquired HTTP response
// body.
type embeddingsTestBody struct {
	io.ReadCloser               // wrapped acquired response body
	closed        *atomic.Int32 // original response close counter
}

// Begin records the embedding response head for later assertions.
func (s *embeddingsTestSink) Begin(head upstream.OutputHead) error { s.head = head; return nil }

// Emit appends event bytes to the fixture response buffer.
func (s *embeddingsTestSink) Emit(event upstream.OutputEvent) error {
	_, err := s.body.Write(event.Data)
	return err
}

// Close increments the fixture close count before delegating body closure.
func (b *embeddingsTestBody) Close() error { b.closed.Add(1); return b.ReadCloser.Close() }

// TestEmbeddingsExecutorLocalTLSAndResourceOwnership serves success and
// rate-limit responses from a local TLS endpoint. It checks request bytes and
// header precedence, usage and model results, redacted diagnostics, and body
// closure before activity release.
func TestEmbeddingsExecutorLocalTLSAndResourceOwnership(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests, closed, released atomic.Int32
			requestBody := []byte(`{"model":"fixture-embedding","input":["one","two"]}`)
			responseBody := `{"data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":7,"prompt_tokens_details":{"image_tokens":2}}}`
			if status != http.StatusOK {
				responseBody = `{"error":{"message":"fixture rate limit"}}`
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, "Bearer fixture-token", r.Header.Get("Authorization"))
				require.Equal(t, "fixture-agent", r.UserAgent())
				require.Equal(t, "final-override", r.Header.Get("X-Test-Order"))
				require.Equal(t, "forwarded", r.Header.Get("X-Forwarded-Test"))
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.Equal(t, requestBody, body)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("x-request-id", "fixture-request")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, responseBody)
			}))
			// Close the local TLS fixture after the attempt and resource assertions,
			// ensuring this case releases its listener before the next status fixture runs.
			defer server.Close()
			failure := errors.New("fixture classified response")
			target := &EmbeddingsTarget{
				ProviderID: 21,
				Model:      "fixture-embedding",
				URL:        server.URL,
				Token:      "fixture-token",
				UserAgent:  "fixture-agent",

				ForwardHeaders: http.Header{"X-Forwarded-Test": {"forwarded"}, "X-Test-Order": {"client"}},

				RequestContext: func(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} },

				Enter: func() (func(), error) {
					return func() { require.EqualValues(t, 1, closed.Load()); released.Add(1) }, nil
				},

				ApplyHeaders: func(headers http.Header) { headers.Set("X-Test-Order", "final-override") },

				Do: func(request *http.Request) (*http.Response, error) {
					response, err := server.Client().Do(request)
					if err == nil {
						response.Body = &embeddingsTestBody{ReadCloser: response.Body, closed: &closed}
					}
					return response, err
				},

				TransportError: func(err error) error { return err },

				ReadErrorBody: func(response *http.Response) []byte {
					body, err := io.ReadAll(response.Body)
					require.NoError(t, err)
					return body
				},

				HTTPError: func(response *http.Response, body []byte) error {
					require.Equal(t, status, response.StatusCode)
					require.Equal(t, responseBody, string(body))
					require.EqualValues(t, 1, closed.Load())
					return failure
				},

				ReadBody: io.ReadAll,

				ReadFailure: func(err error) error { return err },

				WriteHeaders: func(output, input http.Header) { output.Set("x-request-id", input.Get("x-request-id")) },
			}
			sink := &embeddingsTestSink{}
			ctx := telemetry.BeginRequestAttempt(telemetry.WithRequestProvider(t.Context(), 7, "X-Custom"), 2)
			result, err := (EmbeddingsExecutor{}).Execute(ctx, upstream.AttemptInput{Protocol: protocol.ProtocolEmbeddings, Body: requestBody, ResponseModel: "client-alias", Target: target}, sink)
			require.EqualValues(t, 1, requests.Load())
			require.EqualValues(t, 1, closed.Load())
			require.EqualValues(t, 1, released.Load())
			if status == http.StatusOK {
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, sink.head.Status)
				require.Equal(t, telemetry.RequestAttemptFromContext(ctx), result.RequestAttempt)
				require.Equal(t, "fixture-request", result.RequestID)
				require.True(t, result.HasUsage)
				require.True(t, result.Served)
				require.Equal(t, 7, result.Usage.InputTokens)
				require.Equal(t, 2, result.ImageInputTokens)
				require.Equal(t, "client-alias", result.Model)
				require.Equal(t, "fixture-embedding", result.UpstreamModel)
				require.Equal(t, responseBody, sink.body.String())
				require.Equal(t, "fixture-request", sink.head.Header.Get("x-request-id"))
			} else {
				require.ErrorIs(t, err, failure)
				require.Empty(t, sink.body.String())
			}
			require.NotContains(t, target.String(), "fixture-token")
			require.NotContains(t, fmt.Sprintf("%#v", target), "fixture-token")
			require.False(t, strings.Contains(target.String(), server.URL))
			require.False(t, strings.Contains(fmt.Sprintf("%#v", target), server.URL))
		})
	}
}

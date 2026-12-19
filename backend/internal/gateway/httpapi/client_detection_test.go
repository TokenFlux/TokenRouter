package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// Client-format recognition applies a lightweight User-Agent path to model
// reads and stricter payload checks to ordinary Messages. These fixtures supply
// the required headers and body evidence, and verify that already parsed fields
// take precedence over unusable raw JSON.

// newClientContextFixture returns a Gin request context and its response recorder.
func newClientContextFixture(method, path string) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, nil)
	return c, rec
}

// validClaudeCodeBodyJSON supplies the identity prompt and metadata used by strict validation.
func validClaudeCodeBodyJSON() []byte {
	return []byte(`{
		"model":"claude-3-5-sonnet-20241022",
		"system":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}],
		"metadata":{"user_id":"user_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_account__session_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}
	}`)
}

// TestClaudeCodeDetection_FastPathAndStrictPath compares model reads with
// ordinary Messages under CLI and non-CLI headers. Recognition must accept the
// lightweight model path, require valid Messages evidence, and reject unrelated User-Agents.
func TestClaudeCodeDetection_FastPathAndStrictPath(t *testing.T) {
	t.Run("non_cli_user_agent_sets_false", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		c.Request.Header.Set("User-Agent", "curl/8.6.0")
		detected := DetectClaudeCodeRequest(c, validClaudeCodeBodyJSON(), nil, false)
		c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
		require.False(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	})

	t.Run("cli_non_messages_path_sets_true", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodGet, "/v1/models")
		c.Request.Header.Set("User-Agent", "claude-cli/1.0.1")
		detected := DetectClaudeCodeRequest(c, nil, nil, false)
		c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
		require.True(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	})

	t.Run("cli_messages_path_valid_body_sets_true", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		c.Request.Header.Set("User-Agent", "claude-cli/1.0.1")
		c.Request.Header.Set("X-App", "claude-code")
		c.Request.Header.Set("anthropic-beta", "message-batches-2024-09-24")
		c.Request.Header.Set("anthropic-version", "2023-06-01")
		detected := DetectClaudeCodeRequest(c, validClaudeCodeBodyJSON(), nil, false)
		c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
		require.True(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	})

	t.Run("cli_messages_path_invalid_body_sets_false", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		c.Request.Header.Set("User-Agent", "claude-cli/1.0.1")
		// Required headers and body fields are missing for strict client validation.
		detected := DetectClaudeCodeRequest(c, []byte(`{"model":"x"}`), nil, false)
		c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
		require.False(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	})
}

// TestClaudeCodeDetection_ReuseParsedRequest supplies validated parsed fields
// alongside invalid raw JSON. Recognition must succeed from the parsed request,
// protecting callers that already decoded identity evidence from another body decode.
func TestClaudeCodeDetection_ReuseParsedRequest(t *testing.T) {
	t.Run("reuse parsed request without body unmarshal", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		c.Request.Header.Set("User-Agent", "claude-cli/1.0.1")
		c.Request.Header.Set("X-App", "claude-code")
		c.Request.Header.Set("anthropic-beta", "message-batches-2024-09-24")
		c.Request.Header.Set("anthropic-version", "2023-06-01")

		parsedReq, err := requeststate.ParseGatewayRequest(requeststate.NewRequestBodyRef(validClaudeCodeBodyJSON()), "")
		require.NoError(t, err)
		// Supply invalid raw JSON after a valid parse. Successful recognition then
		// demonstrates that the supplied parsed fields take precedence over body decoding.
		detected := DetectClaudeCodeRequest(c, []byte(`{invalid`), parsedReq, false)
		c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
		require.True(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	})
}

// TestClaudeCodeDetection_PropagatesSurfaceType supplies a Desktop 3P
// User-Agent and billing attribution header on /v1/messages. Detection must
// record ClaudeCodeClientDesktop in the Gin request context rather than
// collapsing recognized requests to the legacy CLI default.
func TestClaudeCodeDetection_PropagatesSurfaceType(t *testing.T) {
	c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.333 (external, claude-desktop-3p)")
	c.Request.Header.Set("X-App", "cli")
	c.Request.Header.Set("anthropic-beta", "claude-code-20250219")
	c.Request.Header.Set("anthropic-version", "2023-06-01")

	body := []byte(`{
		"model":"claude-sonnet-4-6",
		"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.333.abc; cc_entrypoint=claude-desktop-3p;"}],
		"metadata":{"user_id":"user_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_account__session_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}
	}`)

	detected := DetectClaudeCodeRequest(c, body, nil, false)
	c.Request = c.Request.WithContext(applyClaudeCodeDetection(c.Request.Context(), detected))
	require.True(t, requeststate.IsClaudeCodeClient(c.Request.Context()))
	require.Equal(t, protocol.ClaudeCodeClientDesktop, requeststate.GetClaudeCodeClientType(c.Request.Context()))
}

// TestPrepareMessageClientContext_PublishesParsedRequest verifies that an
// uncoerced valid Messages body is stored under parsedRequestContextKey for
// reuse, while coerced stream payloads and version-rejected requests do not
// publish a cached parsed request.
func TestPrepareMessageClientContext_PublishesParsedRequest(t *testing.T) {
	t.Run("publishes_uncoerced_body", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		require.NoError(t, PrepareMessageClientContext(c, body, nil))
		raw, ok := c.Get(parsedRequestContextKey)
		require.True(t, ok)
		parsed, ok := raw.(*requeststate.ParsedRequest)
		require.True(t, ok)
		require.Equal(t, "claude-sonnet-4-6", parsed.Model)
		require.True(t, parsed.Stream)
	})

	t.Run("skips_publish_when_stream_coerced", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-6","stream":"true","messages":[{"role":"user","content":"hi"}]}`)
		require.NoError(t, PrepareMessageClientContext(c, body, nil))
		_, ok := c.Get(parsedRequestContextKey)
		require.False(t, ok)
	})

	t.Run("skips_publish_on_version_rejection", func(t *testing.T) {
		c, _ := newClientContextFixture(http.MethodPost, "/v1/messages")
		c.Request.Header.Set("User-Agent", "claude-cli/1.0.1")
		c.Request.Header.Set("X-App", "claude-code")
		c.Request.Header.Set("anthropic-beta", "message-batches-2024-09-24")
		c.Request.Header.Set("anthropic-version", "2023-06-01")
		err := PrepareMessageClientContext(c, validClaudeCodeBodyJSON(), func(context.Context) (string, string) {
			return "2.0.0", ""
		})
		require.Error(t, err)
		_, ok := c.Get(parsedRequestContextKey)
		require.False(t, ok)
	})
}

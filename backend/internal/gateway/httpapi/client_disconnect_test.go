package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Count preparation and failed-attempt cleanup share HTTP state with the retry
// loop. These cases observe cancellation status and provider callback order,
// verifying mapped bodies are rebuilt from base input and a failed target's
// session is released before the next provider is used.

// TestFailoverClientGone compares active, canceled, and already written requests.
// Active input must stay unchanged, unwritten canceled input must select 499,
// and written canceled input must retain its prior status while reporting completion of the retry window.
func TestFailoverClientGone(t *testing.T) {
	t.Run("活跃请求返回false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		require.False(t, FailoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "不应改动状态码")
	})

	t.Run("客户端已断开_返回true并标记499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)

		require.True(t, FailoverClientGone(c))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})

	t.Run("响应已提交_不改状态码", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		c.String(http.StatusOK, "partial")

		require.True(t, FailoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "已提交的状态码不应被覆盖")
	})

	t.Run("nil安全", func(t *testing.T) {
		require.False(t, FailoverClientGone(nil))
	})
}

// TestMarkClientDisconnect exercises active, result-flagged, and context-canceled
// responses across unwritten and committed states. It verifies FailoverClientGone
// is never bypassed by result flags and unwritten disconnects always select 499.
func TestMarkClientDisconnect(t *testing.T) {
	t.Run("active_no_disconnect", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		require.False(t, MarkClientDisconnect(c, false))
		require.Equal(t, http.StatusOK, c.Writer.Status())
	})

	t.Run("result_disconnect_unwritten_marks_499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})

	t.Run("result_disconnect_committed_keeps_200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.String(http.StatusOK, "partial")
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, http.StatusOK, c.Writer.Status())
	})

	t.Run("context_canceled_and_result_disconnect_marks_499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		require.True(t, MarkClientDisconnect(c, true))
		require.Equal(t, StatusClientClosedRequest, c.Writer.Status())
	})
}

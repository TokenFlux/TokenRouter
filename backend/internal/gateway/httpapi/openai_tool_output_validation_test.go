package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// TestValidateOpenAIFunctionCallOutputLogsSafeDiagnostics rejects an HTTP
// request with missing and null call IDs alongside a compaction item. The
// warning log must record bounded structural metadata without copying user
// output content, while writing an HTTP 400 invalid_request_error response.
func TestValidateOpenAIFunctionCallOutputLogsSafeDiagnostics(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	reqLog := zap.New(core)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex-tui/0.172.0 (Windows 10.0.26300; x86_64)")

	secretText := "sensitive-user-output-should-never-appear-in-logs"
	body := []byte(`{"model":"gpt-6.2-astra","input":[` +
		`{"type":"compaction","encrypted_content":"enc_1"},` +
		`{"type":"function_call_output","namespace":"codex_tui","name":"goal_objective","call_id":null,"output":"` + secretText + `"},` +
		`{"type":"function_call_output","output":"` + secretText + `"}` +
		`]}`)

	ok := ValidateOpenAIFunctionCallOutput(c, body, reqLog)
	require.False(t, ok)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "function_call_output requires call_id")

	entries := logs.All()
	require.Len(t, entries, 1)
	fields := entries[0].ContextMap()
	require.Equal(t, "function_call_output_missing_call_id", fields["reason"])
	require.Equal(t, true, fields["is_codex_client"])
	require.Equal(t, int64(3), fields["input_item_count"])
	require.Equal(t, true, fields["has_compaction_item"])
	require.Equal(t, []any{"function_call_output"}, fields["missing_call_id_types"])
	require.Equal(t, []any{"codex_tui:goal_objective", "<unnamed>"}, fields["missing_call_id_labels"])
	require.Equal(t, []any{"null", "absent"}, fields["missing_call_id_value_kinds"])
	for _, value := range fields {
		require.NotContains(t, fmt.Sprint(value), secretText)
	}
}

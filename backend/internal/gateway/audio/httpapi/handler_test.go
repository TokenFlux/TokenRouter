package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// handler_test.go checks audio adapter edge cases.

// TestVoiceMissingBodyPreservesMethodDifference reads requests whose body
// pointer is absent. GET returns empty input successfully, while POST reports
// that a request body is required.
func TestVoiceMissingBodyPreservesMethodDifference(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = &http.Request{Method: http.MethodGet}
	body, err := ReadGrokVoiceBody(c)
	require.NoError(t, err)
	require.Nil(t, body)
	c.Request.Method = http.MethodPost
	_, err = ReadGrokVoiceBody(c)
	require.ErrorContains(t, err, "request body is required")
}

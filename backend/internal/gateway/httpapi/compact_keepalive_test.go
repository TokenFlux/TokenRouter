package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestOpsCaptureWriter_CompactKeepaliveRestoresOriginalWriter installs keepalive
// inside Ops and outer status-reading middleware. Request cleanup must restore
// usable writer delegation so both the outer observation and recorder report HTTP 200.
func TestOpsCaptureWriter_CompactKeepaliveRestoresOriginalWriter(t *testing.T) {
	router := gin.New()
	outerStatus := -1
	router.Use(func(c *gin.Context) {
		c.Next()
		outerStatus = c.Writer.Status()
	})
	router.Use(opsLoggerFixture(nil))
	router.GET("/compact", func(c *gin.Context) {
		MarkOpenAICompactClientStream(c)
		// Hold off the first beat while status selection stops the wrapper.
		// Cleanup must restore the inner Ops writer before outer middleware reads final status.
		stop := StartOpenAICompactSSEKeepalive(c, time.Hour)
		defer stop()
		c.Status(http.StatusOK)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/compact", nil)
	require.NotPanics(t, func() {
		router.ServeHTTP(recorder, request)
	})
	require.Equal(t, http.StatusOK, outerStatus)
	require.Equal(t, http.StatusOK, recorder.Code)
}

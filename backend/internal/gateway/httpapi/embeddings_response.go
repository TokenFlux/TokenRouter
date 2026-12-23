package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
)

// embeddings_response.go writes the original Embeddings response and filtered headers.

// WriteEmbeddingsUpstreamResponse presents buffered upstream bytes with their
// HTTP status and filtered headers. Nil context or response, or a committed
// writer, skips presentation. Content-Type comes from upstream when present
// and defaults to application/json otherwise; the caller owns the
// already-read response body and its closing.
func WriteEmbeddingsUpstreamResponse(c *gin.Context, resp *http.Response, body []byte, filter *egress.CompiledHeaderFilter) {
	if c == nil || resp == nil {
		return
	}
	if c.Writer.Written() {
		return
	}
	if resp.Header != nil {
		egressprovider.WriteFilteredHeaders(c.Writer.Header(), resp.Header, filter)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		c.Writer.Header().Set("Content-Type", ct)
	} else {
		c.Writer.Header().Set("Content-Type", "application/json")
	}
	c.Writer.WriteHeader(resp.StatusCode)
	// Presentation errors stay with the HTTP writer; this adapter has no recovery
	// result to return after committing the upstream status and headers.
	_, _ = c.Writer.Write(body)
}

// WriteEmbeddingsError writes the supplied category and message in an OpenAI
// error object. Callers provide a usable Gin context and decide whether an
// existing response permits another JSON write.
func WriteEmbeddingsError(c *gin.Context, statusCode int, errType, message string) {
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

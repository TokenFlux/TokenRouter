package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// systemone_response.go writes decision errors shared with middleware and upstream callbacks.

// IsSystemOneEndpoint reports whether a path is exactly the SystemOne endpoint
// after removing one trailing slash. Additional path segments or another
// remaining slash do not match this endpoint predicate.
func IsSystemOneEndpoint(path string) bool {
	return strings.TrimSuffix(path, "/") == EndpointSystemOne
}

// WriteSystemOneError writes the SystemOne gateway error envelope while the
// response is unwritten. Empty code and param values are omitted; once a
// response was written, this helper returns without adding another error body.
func WriteSystemOneError(c *gin.Context, status int, kind, code, param, message string) {
	if c.Writer.Written() {
		return
	}
	value := gin.H{"type": kind, "message": message}
	if code != "" {
		value["code"] = code
	}
	if param != "" {
		value["param"] = param
	}
	c.JSON(status, gin.H{"error": value})
}

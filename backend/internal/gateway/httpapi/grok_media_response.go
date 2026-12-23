package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// grok_media_response.go serves video headers, resource paths and Grok API errors.

// WriteGrokMediaErrorResponse writes trimmed error fields when the response
// is still uncommitted. Missing context or writer, or any prior commitment,
// skips presentation so an existing media response stays intact.
func WriteGrokMediaErrorResponse(c *gin.Context, statusCode int, errType, message string) {
	if c == nil || c.Writer == nil || c.Writer.Written() {
		return
	}
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    strings.TrimSpace(errType),
			"message": strings.TrimSpace(message),
		},
	})
}

// WriteGrokMediaContentResponse copies a video download with range and
// content headers, returning the copy error. Context, response and response
// body are required. The optional committed callback runs after setting
// status and before copying bytes; the caller closes the upstream body after
// this function returns.
func WriteGrokMediaContentResponse(c *gin.Context, resp *http.Response, committed func()) error {
	if c == nil || resp == nil || resp.Body == nil {
		return fmt.Errorf("grok media content response is incomplete")
	}

	for _, name := range []string{
		"Content-Type",
		"Content-Length",
		"Content-Range",
		"Accept-Ranges",
		"Content-Disposition",
	} {
		if value := strings.TrimSpace(resp.Header.Get(name)); value != "" {
			c.Header(name, value)
		}
	}
	// Explicit download headers take precedence. Supply known transport length
	// and a generic binary type when upstream headers leave those values absent.
	if strings.TrimSpace(c.Writer.Header().Get("Content-Length")) == "" && resp.ContentLength >= 0 {
		c.Header("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	if strings.TrimSpace(c.Writer.Header().Get("Content-Type")) == "" {
		c.Header("Content-Type", "application/octet-stream")
	}
	// Notify optional commitment bookkeeping before copying so the owner treats a
	// later read failure as a possibly partial download when choosing terminal handling.
	c.Status(resp.StatusCode)
	if committed != nil {
		committed()
	}
	_, err := io.Copy(c.Writer, resp.Body)
	return err
}

// GrokMediaContentProxyURL builds a relative download route for a nonblank
// task identifier. Missing request data returns an empty string. Incoming
// paths beginning with /v1/ select that prefix, while other paths select the
// bare video route.
//
// The task identifier loses surrounding slashes and is path-escaped as one
// segment before appending /content. This keeps an internal slash encoded in
// the identifier, allowing generated status responses to refer back to the
// same task through either registered route family.
func GrokMediaContentProxyURL(c *gin.Context, requestID string) string {
	if c == nil || c.Request == nil || c.Request.URL == nil || strings.TrimSpace(requestID) == "" {
		return ""
	}
	pathPrefix := ""
	if strings.HasPrefix(c.Request.URL.Path, "/v1/") {
		pathPrefix = "/v1"
	}
	// Escape the task as one segment before appending the content suffix so IDs
	// containing internal slashes remain task identifiers in the generated route.
	return pathPrefix + "/videos/" + url.PathEscape(strings.Trim(requestID, "/")) + "/content"
}

package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// provider_terminology.go validates administrator provider field names before
// downstream request binding.
// Selected administrator resources use provider field names for local
// identifiers while nested upstream credentials can still contain account
// fields. Query keys and top-level JSON object keys are checked before handlers
// bind input, and accepted JSON bytes are restored for the next binder.
//
// The check recognizes exact account or accounts components separated by
// underscores. It chooses resource sections from the path after removing the
// administrator prefix, so route assembly determines where this middleware is
// installed. Empty or whitespace-only bodies (including chunked requests with
// ContentLength == -1) and top-level JSON arrays pass through untouched. Invalid
// JSON and detected legacy keys abort with 400.

// ProviderTerminology rejects legacy query keys and top-level JSON fields for
// selected administrator resource sections. Mount it on the intended
// administrator group: section detection removes the expected prefix but does
// not independently authenticate or require that prefix. Matching uses exact
// account or accounts underscore components.
//
// Nested JSON keys remain available to upstream credential payloads and are not
// recursively decoded. Nonempty JSON object bodies are inspected with
// json.RawMessage values so only top-level keys are parsed; accepted body bytes
// are restored before downstream ordinary binding.
func ProviderTerminology() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := strings.TrimPrefix(c.Request.URL.Path, "/api/v1/admin/")
		section, _, _ := strings.Cut(path, "/")
		switch section {
		case "providers", "groups", "pricing-configs", "proxies", "settings", "ops", "usage", "dashboard":
		default:
			c.Next()
			return
		}
		legacy := func(key string) bool {
			for part := range strings.SplitSeq(key, "_") {
				if part == "account" || part == "accounts" {
					return true
				}
			}
			return false
		}
		reject := func(key string) {
			response.BadRequest(c, "field "+key+" has been renamed to "+strings.ReplaceAll(key, "account", "provider"))
			c.Abort()
		}
		for key := range c.Request.URL.Query() {
			if legacy(key) {
				reject(key)
				return
			}
		}
		// Inspect top-level JSON object keys before the handler binds its request
		// type. Nested credential objects remain outside this local identifier check.
		if c.ContentType() == "application/json" && c.Request.Body != nil && c.Request.ContentLength != 0 {
			var body []byte
			if cached, ok := c.Get(gin.BodyBytesKey); ok {
				if raw, ok := cached.([]byte); ok {
					body = raw
				}
			}
			if body == nil {
				var err error
				body, err = io.ReadAll(c.Request.Body)
				if err != nil {
					response.BadRequest(c, "Invalid request: "+err.Error())
					c.Abort()
					return
				}
				c.Set(gin.BodyBytesKey, body)
			}
			restoreBody := func() {
				c.Request.Body = io.NopCloser(bytes.NewReader(body))
			}
			trimmed := bytes.TrimSpace(body)
			if len(trimmed) == 0 || trimmed[0] == '[' {
				// Chunked empty bodies (ContentLength == -1) and top-level JSON arrays
				// have no top-level object keys; restore bytes and let the handler bind.
				restoreBody()
				c.Next()
				return
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(trimmed, &fields); err != nil {
				response.BadRequest(c, "Invalid request: "+err.Error())
				c.Abort()
				return
			}
			for key := range fields {
				if legacy(key) {
					reject(key)
					return
				}
			}
			restoreBody()
		}
		c.Next()
	}
}

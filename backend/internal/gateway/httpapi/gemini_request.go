package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// googleErrorWrittenKey deduplicates final errors after retries have ended, without
// treating a successful response terminal as a previously delivered error.
const googleErrorWrittenKey = "google_final_error_written"

// gemini_request.go handles Google URL actions and shared error envelopes.

// GeminiPathParseError carries the client-visible native model-action path
// failure.
type GeminiPathParseError struct {
	message string // client path error
}

// WriteGoogleError writes a Google JSON error with the selected HTTP status.
// Model-attribute failure state can replace status and message before the
// shared HTTP-to-Google status mapping chooses the error name.
func WriteGoogleError(c *gin.Context, status int, message string) {
	status, message = ModelAttributeError(c, status, message)
	body, _ := json.Marshal(gin.H{"error": gin.H{"code": status, "message": message, "status": httpx.HTTPStatusToGoogleStatus(status)}})
	WriteGoogleErrorBody(c, status, body)
}

// Error returns the client-facing message stored in this path parse error.
func (e *GeminiPathParseError) Error() string { return e.message }

// ParseGeminiModelAction separates the model from its action after trimming
// the path. The final colon wins over the final slash so composite prefixes and
// nested model IDs remain intact; missing or malformed separators return a path
// error, while action validity is left to downstream execution.
func ParseGeminiModelAction(rest string) (model string, action string, err error) {
	model, _, action, err = parseGeminiModelAction(rest)
	return model, action, err
}

// parseGeminiModelAction splits rest into model, delimiter, and action while
// preserving whether the client used colon or slash syntax for later rewriting.
func parseGeminiModelAction(rest string) (model, sep, action string, err error) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", "", &GeminiPathParseError{"missing path"}
	}

	// Standard syntax: {model}:{action}. Splitting at the last colon preserves
	// colons or slashes embedded in composite prefixes and model identifiers.
	if i := strings.LastIndex(rest, ":"); i > 0 && i < len(rest)-1 {
		return rest[:i], ":", rest[i+1:], nil
	}

	// Slash syntax accepts clients using a path action. Keep it after the colon
	// branch so an input containing both separators follows the native delimiter,
	// and split at the last slash to preserve composite prefixes or nested IDs.
	if i := strings.LastIndex(rest, "/"); i > 0 && i < len(rest)-1 {
		return rest[:i], "/", rest[i+1:], nil
	}

	return "", "", "", &GeminiPathParseError{"invalid model action path"}
}

// BeginGoogleError selects one final error for the active Google-backed response.
// Cancellation suppresses output to a departed client. A previous successful
// terminal does not prevent a later explicit provider error from being reported.
func BeginGoogleError(c *gin.Context) bool {
	if c.GetBool(googleErrorWrittenKey) || (c.Request != nil && c.Request.Context().Err() != nil) {
		return false
	}
	c.Set(googleErrorWrittenKey, true)
	MarkResponseCommitted(c)
	return true
}

// WriteGoogleErrorBody chooses JSON or native data-only SSE for final Google errors.
// Existing JSON error fields survive normalization; non-JSON responses become a
// safe Google envelope. A committed SSE response retains its HTTP status.
//
// Local error delivery excludes upstream timing and carries a terminal marker
// through the complete writer chain. This stops idle heartbeats atomically with
// accepted bytes, including errors that arrive after heartbeat-only HTTP commitment.
// Deduplication happens before delivery so a failed client write cannot trigger
// another attempt to present the same terminal from an outer error handler.
func WriteGoogleErrorBody(c *gin.Context, status int, body []byte) {
	if !BeginGoogleError(c) {
		return
	}
	if !CommittedSSE(c) {
		c.Data(status, "application/json; charset=utf-8", body)
		return
	}
	message := logredact.SanitizeUpstreamQueries(upstream.ExtractErrorMessage(body))
	if message == "" {
		message = http.StatusText(status)
	}
	value := gjson.GetBytes(body, "error")
	if !json.Valid(body) || !value.IsObject() {
		body, _ = json.Marshal(gin.H{"error": gin.H{"code": status, "message": message, "status": httpx.HTTPStatusToGoogleStatus(status)}})
	}
	// Complete the native error envelope without discarding provider details.
	// Sanitized messages prevent upstream query credentials from entering client errors.
	body, _ = sjson.SetBytes(body, "error.message", message)
	code := int(gjson.GetBytes(body, "error.code").Int())
	if code < 400 || code > 599 {
		code = status
	}
	body, _ = sjson.SetBytes(body, "error.code", code)
	if name := gjson.GetBytes(body, "error.status"); name.Type != gjson.String || name.String() == "" {
		body, _ = sjson.SetBytes(body, "error.status", httpx.HTTPStatusToGoogleStatus(code))
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, body)
	MarkOpsStreamFailure(c, "upstream_error", "", message, status)
	EmitLocalTerminalSSE(c, []byte("data: "+compact.String()+"\n\n"))
}

package httpapi

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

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
	writeGoogleErrorBody(c, status, body)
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

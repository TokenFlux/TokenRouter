package audio

import (
	"encoding/json"
	"strings"
)

// speech_input.go extracts the original billable synthesis input.

// TTSInputText returns the trimmed first string in input, text, then prompt
// order. A blank string stops selection with empty text; null or nonstring
// values permit a later field, while invalid JSON returns empty.
func TTSInputText(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload map[string]json.RawMessage
	// Malformed request JSON supplies no usable text field, so return the
	// empty extraction result and let the request adapter own validation.
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	for _, key := range []string{"input", "text", "prompt"} {
		if raw, ok := payload[key]; ok {
			// Skip null and nonstring fields so the next supported text key can
			// supply input; a decoded empty string still wins by field priority.
			if len(raw) == 0 || raw[0] != '"' {
				continue
			}
			var value string
			if json.Unmarshal(raw, &value) == nil {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

package requeststate

import (
	"strings"

	"github.com/tidwall/gjson"
)

// required_model.go identifies required models on auxiliary entries.

// RequiredModel extracts a nonblank string model with gjson and reports its
// presence. The trim argument controls returned spelling after blank
// validation; callers validate the complete JSON payload separately.
func RequiredModel(body []byte, trim bool) (string, bool) {
	value := gjson.GetBytes(body, "model")
	if !value.Exists() || value.Type != gjson.String || strings.TrimSpace(value.String()) == "" {
		return "", false
	}
	if trim {
		return strings.TrimSpace(value.String()), true
	}
	return value.String(), true
}

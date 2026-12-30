package openai

import (
	"encoding/json"
)

// alpha_search_codec.go removes Responses-only fields from Alpha Search input.

// openAIAlphaSearchUnsupportedBodyFields names Responses-only fields removed before
// standalone SearchRequest forwarding, where these parameters are unsupported.
var openAIAlphaSearchUnsupportedBodyFields = [...]string{
	// Codex alpha/search uses SearchRequest. Responses fields forwarded by clients
	// or proxies, such as prompt_cache_key, cause Unknown parameter errors here.
	"prompt_cache_key",
	"prompt_cache_retention",
	"store",
}

// SanitizeOpenAIAlphaSearchBody removes unsupported top-level Responses fields
// from an Alpha Search object. Empty, malformed, null, and already-compatible
// inputs return their existing bytes; changed objects are encoded again and may
// change formatting.
func SanitizeOpenAIAlphaSearchBody(body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	var obj map[string]json.RawMessage
	// Sanitization is best effort: preserve unparsed input for the endpoint to
	// validate rather than rejecting it while removing optional compatibility fields.
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, nil
	}
	changed := false
	for _, field := range openAIAlphaSearchUnsupportedBodyFields {
		if _, ok := obj[field]; ok {
			// Remove only known Responses parameters; remaining RawMessage values keep
			// their JSON payloads for the standalone SearchRequest endpoint to validate.
			delete(obj, field)
			changed = true
		}
	}
	if !changed {
		return body, nil
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return out, nil
}

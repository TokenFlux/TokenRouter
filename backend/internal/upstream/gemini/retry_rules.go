package gemini

import (
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	googlewire "github.com/TokenFlux/TokenRouter/internal/protocol/google"
)

// retry_rules.go classifies Gemini recovery signals, applies retry backoff,
// and estimates tokens from prompt text.
// Gemini exchanges use retry classification and local token estimates when an
// upstream operation needs recovery. The retry delay adds jitter to the capped
// exponential base, while text estimation reads ordinary prompt text as an
// approximation for countTokens responses when OAuth scopes prevent that
// action.

// IsGeminiSignatureRelatedError checks extracted platform error text for a
// signature marker. If extraction yields blank text, it searches the full body
// instead; matching is case-insensitive and includes the broad signature
// substring.
func IsGeminiSignatureRelatedError(respBody []byte) bool {
	msg := strings.ToLower(strings.TrimSpace(googlewire.ExtractPlatformMessage(respBody)))
	// Use the raw body when structured platform text is missing so legacy or
	// malformed error envelopes can still trigger the signature recovery
	// classifier.
	if msg == "" {
		msg = strings.ToLower(string(respBody))
	}
	return strings.Contains(msg, "thought_signature") || strings.Contains(msg, "signature")
}

// IsGeminiInsufficientScope recognizes OAuth scope rejection in the challenge
// header or response body. Header and body matches are case-insensitive;
// callers supply the HTTP status when deciding whether to substitute a local
// estimate.
func IsGeminiInsufficientScope(headers http.Header, body []byte) bool {
	if strings.Contains(strings.ToLower(headers.Get("Www-Authenticate")), "insufficient_scope") {
		return true
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "insufficient authentication scopes") || strings.Contains(lower, "access_token_scope_insufficient")
}

// EstimateGeminiCountTokens sums approximate counts for camelCase
// systemInstruction and contents text parts. Blank and nontext parts
// contribute zero, and malformed or alternate field shapes can yield partial
// or empty observations; this value is separate from upstream usage.
func EstimateGeminiCountTokens(reqBody []byte) int {
	total := 0

	// Count system text separately from conversation parts because both are
	// prompt inputs for the local scope-rejection response, while image and tool
	// data have no estimate here.
	gjson.GetBytes(reqBody, "systemInstruction.parts").ForEach(func(_, part gjson.Result) bool {
		if t := strings.TrimSpace(part.Get("text").String()); t != "" {
			total += EstimateTokensForText(t)
		}
		return true
	})

	gjson.GetBytes(reqBody, "contents").ForEach(func(_, content gjson.Result) bool {
		content.Get("parts").ForEach(func(_, part gjson.Result) bool {
			if t := strings.TrimSpace(part.Get("text").String()); t != "" {
				total += EstimateTokensForText(t)
			}
			return true
		})
		return true
	})

	if total < 0 {
		return 0
	}
	return total
}

// EstimateTokensForText returns an approximate token count after trimming the
// text. At least eighty percent ASCII runes selects the rounded-up
// four-runes-per-token estimate; other text uses one token per rune, and blank
// text returns zero.
func EstimateTokensForText(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	runes := []rune(s)
	if len(runes) == 0 {
		return 0
	}
	ascii := 0
	for _, r := range runes {
		if r <= 0x7f {
			ascii++
		}
	}
	asciiRatio := float64(ascii) / float64(len(runes))
	if asciiRatio >= 0.8 {
		// Use the ASCII-dominant estimate and round upward so a nonempty tail
		// shorter than four runes still contributes one token.
		return (len(runes) + 3) / 4
	}
	// Count each rune when the text crosses the non-ASCII threshold because the
	// four-rune estimate is reserved for ASCII-dominant prompt text.
	return len(runes)
}

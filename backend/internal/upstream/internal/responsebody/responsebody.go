package responsebody

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
)

// responsebody.go reads bounded upstream HTTP response bodies, decodes bounded
// JSON payloads, and redacts and truncates diagnostic error text.
// Buffered reads inspect one byte past maxBytes so callers can distinguish an
// exact-size response from an oversized payload before decoding. Diagnostic
// helpers bound the bytes fed into redaction first, preserving nested
// machine-readable JSON error.code values used by refresh classifiers while
// keeping top-level OAuth authorization codes and secrets masked.

// Default limits govern buffered upstream JSON reads and error diagnostics.
const (
	// DefaultMaxBytes caps buffered upstream control-plane JSON responses when a
	// caller passes a nonpositive limit.
	DefaultMaxBytes int64 = 4 << 20
	// DefaultErrorBodyMaxBytes caps diagnostic error text returned in upstream
	// errors when a caller passes a nonpositive limit.
	DefaultErrorBodyMaxBytes = 2048

	// maxErrorRedactBytes bounds bytes supplied to JSON or regex redaction while
	// leaving headroom past DefaultErrorBodyMaxBytes so secrets straddling the
	// truncation cut are masked before truncation.
	maxErrorRedactBytes = 64 << 10
	// truncatedSuffix marks diagnostic error bodies shortened by a byte cap.
	truncatedSuffix = "...(truncated)"
	// maxPreservedErrorCodeBytes bounds restored nested error.code identifiers.
	maxPreservedErrorCodeBytes = 64
)

// ErrTooLarge reports that a response body exceeded the configured byte limit.
var ErrTooLarge = errors.New("upstream response body too large")

// ReadLimited reads the complete body from reader when it fits within maxBytes,
// inspecting one extra byte to detect overflow. Nonpositive maxBytes selects
// DefaultMaxBytes. Nil readers, read errors, and oversized bodies return an
// error with no bytes; callers own closing reader.
func ReadLimited(reader io.Reader, maxBytes int64) ([]byte, error) {
	if reader == nil {
		return nil, errors.New("response body is nil")
	}
	limit := resolveReadLimit(maxBytes)
	body, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	effectiveMax := maxBytes
	if effectiveMax <= 0 {
		effectiveMax = DefaultMaxBytes
	}
	if int64(len(body)) > effectiveMax {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrTooLarge, effectiveMax)
	}
	return body, nil
}

// ReadPrefix reads up to maxBytes from reader and reports whether additional
// bytes remained beyond the cap. Nonpositive maxBytes selects DefaultMaxBytes.
// Any bytes captured before a read error are returned alongside the error so
// callers can retain status diagnostics; callers own closing reader.
func ReadPrefix(reader io.Reader, maxBytes int64) ([]byte, bool, error) {
	if reader == nil {
		return nil, false, errors.New("response body is nil")
	}
	effectiveMax := maxBytes
	if effectiveMax <= 0 {
		effectiveMax = DefaultMaxBytes
	}
	body, err := io.ReadAll(io.LimitReader(reader, resolveReadLimit(effectiveMax)))
	if int64(len(body)) > effectiveMax {
		return body[:effectiveMax], true, err
	}
	return body, false, err
}

// DecodeJSONLimited reads at most maxBytes from reader and unmarshals the JSON
// payload into dst. Oversized bodies return an error wrapping ErrTooLarge
// instead of passing truncated input to json.Unmarshal.
func DecodeJSONLimited(reader io.Reader, maxBytes int64, dst any) error {
	body, err := ReadLimited(reader, maxBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

// ReadErrorBody reads a bounded diagnostic prefix from reader, redacts
// recognized secrets, and truncates the result to maxBytes (plus a truncation
// suffix when shortened). Read errors are ignored so callers preserve the
// upstream HTTP status alongside any bytes that arrived.
func ReadErrorBody(reader io.Reader, maxBytes int, extraKeys ...string) string {
	limit := resolveErrorBodyMaxBytes(maxBytes)
	body, truncated, _ := ReadPrefix(reader, int64(errorRedactLimit(limit)))
	formatted := formatErrorBody(body, limit, truncated, extraKeys)
	return formatted
}

// FormatErrorBody trims, redacts, and truncates body for inclusion in upstream
// error messages. Nonpositive maxBytes selects DefaultErrorBodyMaxBytes.
// Recognized secrets are masked via logredact.RedactText; nested JSON
// error.code values that are numbers or short ASCII identifiers are preserved
// so callers can classify non-retryable OAuth errors without exposing top-level
// authorization code fields.
func FormatErrorBody(body []byte, maxBytes int, extraKeys ...string) string {
	return formatErrorBody(body, resolveErrorBodyMaxBytes(maxBytes), false, extraKeys)
}

func formatErrorBody(body []byte, maxBytes int, alreadyTruncated bool, extraKeys []string) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		if alreadyTruncated {
			return truncatedSuffix
		}
		return ""
	}

	redactCap := errorRedactLimit(maxBytes)
	truncated := alreadyTruncated
	candidate := trimmed
	if len(candidate) > redactCap {
		candidate = logredact.TruncateUTF8(candidate, redactCap)
		truncated = true
	}

	redacted := logredact.RedactText(candidate, extraKeys...)
	if !truncated {
		redacted = preserveNestedErrorCode(candidate, redacted)
	}

	if len(redacted) > maxBytes {
		return logredact.TruncateUTF8(redacted, maxBytes) + truncatedSuffix
	}
	if truncated {
		return redacted + truncatedSuffix
	}
	return redacted
}

// preserveNestedErrorCode restores a machine-readable JSON error.code field
// when candidate is a valid JSON object whose error member is an object with a
// numeric or short ASCII identifier code. Top-level code fields remain masked.
func preserveNestedErrorCode(candidate, redacted string) string {
	raw := []byte(candidate)
	if !json.Valid(raw) {
		return redacted
	}
	code, ok := extractSafeNestedErrorCode(raw)
	if !ok {
		return redacted
	}

	dec := json.NewDecoder(strings.NewReader(redacted))
	dec.UseNumber()
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil {
		return redacted
	}
	errObj, ok := parsed["error"].(map[string]any)
	if !ok {
		return redacted
	}
	if _, hasCode := errObj["code"]; !hasCode {
		return redacted
	}
	errObj["code"] = code
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return redacted
	}
	return string(encoded)
}

func extractSafeNestedErrorCode(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil {
		return nil, false
	}
	errObj, ok := parsed["error"].(map[string]any)
	if !ok {
		return nil, false
	}
	code, ok := errObj["code"]
	if !ok || code == nil {
		return nil, false
	}
	switch v := code.(type) {
	case json.Number:
		return v, true
	case string:
		if isSafeErrorCode(v) {
			return v, true
		}
	}
	return nil, false
}

func isSafeErrorCode(code string) bool {
	if code == "" || len(code) > maxPreservedErrorCodeBytes {
		return false
	}
	for i := range len(code) {
		c := code[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func resolveReadLimit(maxBytes int64) int64 {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBytes == math.MaxInt64 {
		return math.MaxInt64
	}
	return maxBytes + 1
}

func resolveErrorBodyMaxBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return DefaultErrorBodyMaxBytes
	}
	return maxBytes
}

func errorRedactLimit(maxBytes int) int {
	return max(maxBytes*4, maxErrorRedactBytes)
}

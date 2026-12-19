package audit

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
)

// TestMaskAuditCredential covers empty, short, and long credential inputs at the
// masking cutoff. Display output must match the shared masker and keep full long
// credentials out of audit text.
func TestMaskAuditCredential(t *testing.T) {
	cases := []struct {
		name string // credential size scenario
		in   string // supplied credential text
		want string // expected masked display
	}{
		{"empty", "", ""},
		{"short", "abc", "****"},
		{"boundary_14", "12345678901234", "****"},
		{"long", "sk-ant-api03-abcdefghijklmnop1234", "sk-ant****1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := logredact.MaskCredential(tc.in)
			if got != tc.want {
				t.Fatalf("MaskAuditCredential(%q) = %q, want %q", tc.in, got, tc.want)
			}
			// The masked result must not contain the complete credential.
			if len(tc.in) > 14 && strings.Contains(got, tc.in) {
				t.Fatalf("masked value leaks full credential: %q", got)
			}
		})
	}
}

// TestRedactBodyRetainsExactNumbers covers identifiers beyond floating-point integer precision and precise decimal text.
// Redaction must preserve their original spelling so stored audit text describes the identifiers and amounts that were actually submitted.
func TestRedactBodyRetainsExactNumbers(t *testing.T) {
	raw := []byte(`{"user_ids":[9007199254740993],"amount":1234567890.123456789}`)
	got := NewRedactor(nil).RedactBody(raw, "application/json")
	if !strings.Contains(got, "9007199254740993") || !strings.Contains(got, "1234567890.123456789") {
		t.Fatalf("numeric values changed: %s", got)
	}
}

// TestRedactBodyTruncatesMultibyteUTF8Safely verifies that JSON bodies exceeding
// auditRequestBodyMaxBytes containing three-byte Chinese runes stay valid UTF-8
// across all three byte alignments, preserve redaction, and stay free of NUL bytes.
func TestRedactBodyTruncatesMultibyteUTF8Safely(t *testing.T) {
	redactor := NewRedactor(nil)
	const suffix = "...<truncated>"
	for pad := range 3 {
		t.Run(fmt.Sprintf("pad_%d", pad), func(t *testing.T) {
			raw := []byte(`{"password":"secret-value","pad":"` + strings.Repeat("a", pad) + `","note":"` + strings.Repeat("中", 6000) + `"}`)
			got := redactor.RedactBody(raw, "application/json")
			if !strings.HasSuffix(got, suffix) {
				t.Fatalf("expected truncated suffix, got tail %q", got[max(0, len(got)-32):])
			}
			prefix := strings.TrimSuffix(got, suffix)
			if len(prefix) > auditRequestBodyMaxBytes {
				t.Fatalf("truncated prefix length %d exceeds %d", len(prefix), auditRequestBodyMaxBytes)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("truncated body is not valid UTF-8")
			}
			if strings.ContainsRune(got, '\x00') {
				t.Fatalf("truncated body contains NUL byte")
			}
			if strings.Contains(got, "secret-value") {
				t.Fatalf("truncated body leaked sensitive field")
			}
		})
	}
}

// TestRedactBodySanitizesNonJSONContentType verifies that NUL bytes and invalid
// UTF-8 sequences in non-JSON content-type headers are stripped from omission text.
func TestRedactBodySanitizesNonJSONContentType(t *testing.T) {
	got := NewRedactor(nil).RedactBody([]byte("plain"), "text/plain\x00;\xffbad")
	if !utf8.ValidString(got) || strings.ContainsRune(got, '\x00') {
		t.Fatalf("omission marker is not valid NUL-free UTF-8: %q", got)
	}
}

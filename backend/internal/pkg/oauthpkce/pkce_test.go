package oauthpkce

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// TestRandomBytes requests zero and several positive byte counts from the
// shared random helper and compares two thirty-two-byte samples. Every call
// must return the requested length without error, and independent samples must
// differ during the run.
func TestRandomBytes(t *testing.T) {
	for _, size := range []int{0, 1, 16, 32, 64, 128} {
		sample, err := RandomBytes(size)
		if err != nil {
			t.Fatalf("RandomBytes(%d) failed: %v", size, err)
		}
		if len(sample) != size {
			t.Fatalf("RandomBytes(%d) length=%d, want %d", size, len(sample), size)
		}
	}

	first, err := RandomBytes(32)
	if err != nil {
		t.Fatal(err)
	}
	second, err := RandomBytes(32)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("expected independent 32-byte random samples to differ")
	}
}

// TestBase64URL encodes empty, single-byte, multi-byte, and high-bit inputs
// that produce padding or punctuation in standard base64. Every result must
// omit equals padding and plus or slash characters while round-tripping
// through unpadded URL-safe decoding.
func TestBase64URL(t *testing.T) {
	tests := []struct {
		name  string // input case label
		input []byte // source byte sequence
	}{
		{name: "empty", input: []byte{}},
		{name: "single high byte", input: []byte{0xff}},
		{name: "url punctuation bytes", input: []byte{0xfb, 0xff}},
		{name: "multi byte", input: []byte{0x01, 0x02, 0x03, 0x04, 0x05}},
		{name: "all zero", input: []byte{0x00, 0x00, 0x00}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded := Base64URL(tt.input)
			if strings.ContainsAny(encoded, "+/=") {
				t.Fatalf("Base64URL(%v) contains non-base64url or padding characters: %q", tt.input, encoded)
			}
			decoded, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil || !bytes.Equal(decoded, tt.input) {
				t.Fatalf("Base64URL(%v) round-trip mismatch: decoded=%v err=%v", tt.input, decoded, err)
			}
		})
	}
}

// TestPlatformVerifierFormats generates pairs of base64url and hexadecimal
// verifiers and decodes their text. Base64url verifiers must contain 32
// unpadded URL-safe bytes in 43 characters, hexadecimal verifiers must contain
// 64 lowercase bytes in 128 characters, and consecutive samples must differ.
func TestPlatformVerifierFormats(t *testing.T) {
	verifier, err := Verifier()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(verifier, "+/=") {
		t.Fatalf("base64 verifier contains disallowed characters: %q", verifier)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(verifier)
	if err != nil || len(decoded) != 32 || len(verifier) != 43 {
		t.Fatalf("invalid base64 verifier: length=%d decoded=%d err=%v", len(verifier), len(decoded), err)
	}
	secondVerifier, err := Verifier()
	if err != nil {
		t.Fatal(err)
	}
	if verifier == secondVerifier {
		t.Fatal("expected consecutive base64url verifiers to differ")
	}

	hexVerifier, err := HexVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(hexVerifier) != hexVerifier {
		t.Fatalf("expected lowercase hex verifier, got %q", hexVerifier)
	}
	decoded, err = hex.DecodeString(hexVerifier)
	if err != nil || len(decoded) != 64 || len(hexVerifier) != 128 {
		t.Fatalf("invalid hex verifier: length=%d decoded=%d err=%v", len(hexVerifier), len(decoded), err)
	}
	secondHexVerifier, err := HexVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if hexVerifier == secondHexVerifier {
		t.Fatal("expected consecutive hex verifiers to differ")
	}
}

// TestS256RFCVector supplies known PKCE verifiers including the RFC 7636
// Appendix B vector and checks challenge determinism, distinctness, and
// alphabet rules. Every S256 challenge must match its expected SHA-256
// unpadded URL-safe digest without padding or standard-base64 punctuation.
func TestS256RFCVector(t *testing.T) {
	const rfcVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const rfcChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := Challenge(rfcVerifier); got != rfcChallenge {
		t.Fatalf("unexpected RFC challenge: got %q, want %q", got, rfcChallenge)
	}
	sum := sha256.Sum256([]byte(rfcVerifier))
	if expected := strings.TrimRight(base64.URLEncoding.EncodeToString(sum[:]), "="); Challenge(rfcVerifier) != expected {
		t.Fatalf("RFC challenge differed from independent SHA-256 base64url digest: %q", expected)
	}

	if got := Challenge("verifier"); got != "iMnq5o6zALKXGivsnlom_0F5_WYda32GHkxlV7mq7hQ" {
		t.Fatalf("unexpected fixed verifier challenge: %q", got)
	}

	for _, sample := range []string{"test-verifier", "test-verifier-string", "another-verifier"} {
		if got := Challenge(sample); strings.ContainsAny(got, "+/=") {
			t.Fatalf("Challenge(%q) contains disallowed characters: %q", sample, got)
		}
	}

	firstChallenge := Challenge("same-verifier")
	secondChallenge := Challenge("same-verifier")
	if firstChallenge != secondChallenge {
		t.Fatalf("expected identical verifier inputs to produce identical challenges: %q vs %q", firstChallenge, secondChallenge)
	}
	if Challenge("verifier-1") == Challenge("verifier-2") {
		t.Fatal("expected distinct verifier inputs to produce distinct challenges")
	}
}

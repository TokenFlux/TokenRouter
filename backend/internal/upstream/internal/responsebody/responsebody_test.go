package responsebody

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type failingReader struct {
	prefix string
	err    error
	sent   bool
}

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, r.prefix)
		return n, r.err
	}
	return 0, r.err
}

// TestReadLimited checks exact-limit acceptance, one-byte-over rejection, nil
// readers, and underlying read errors.
func TestReadLimited(t *testing.T) {
	t.Parallel()

	got, err := ReadLimited(strings.NewReader("1234"), 4)
	require.NoError(t, err)
	require.Equal(t, "1234", string(got))

	got, err = ReadLimited(strings.NewReader("12345"), 4)
	require.Nil(t, got)
	require.ErrorIs(t, err, ErrTooLarge)
	require.ErrorContains(t, err, "exceeds 4 bytes")

	_, err = ReadLimited(nil, 4)
	require.Error(t, err)

	boom := errors.New("boom")
	_, err = ReadLimited(&failingReader{err: boom}, 4)
	require.ErrorIs(t, err, boom)
}

// TestReadPrefix verifies bounded prefix capture, truncation detection, and
// partial-byte retention on read failure.
func TestReadPrefix(t *testing.T) {
	t.Parallel()

	got, truncated, err := ReadPrefix(strings.NewReader("abcd"), 4)
	require.NoError(t, err)
	require.False(t, truncated)
	require.Equal(t, "abcd", string(got))

	got, truncated, err = ReadPrefix(strings.NewReader("abcde"), 4)
	require.NoError(t, err)
	require.True(t, truncated)
	require.Equal(t, "abcd", string(got))

	boom := errors.New("read failed")
	got, truncated, err = ReadPrefix(&failingReader{prefix: "ab", err: boom}, 4)
	require.ErrorIs(t, err, boom)
	require.False(t, truncated)
	require.Equal(t, "ab", string(got))
}

// TestDecodeJSONLimited verifies valid bounded JSON decoding and ErrTooLarge on
// payloads exceeding the byte limit.
func TestDecodeJSONLimited(t *testing.T) {
	t.Parallel()

	var dst struct {
		OK bool `json:"ok"`
	}
	require.NoError(t, DecodeJSONLimited(strings.NewReader(`{"ok":true}`), 64, &dst))
	require.True(t, dst.OK)

	err := DecodeJSONLimited(strings.NewReader(`{"ok":true,"pad":"1234567890"}`), 10, &dst)
	require.ErrorIs(t, err, ErrTooLarge)
}

// TestFormatErrorBody_RedactsSecretsAndPreservesNestedErrorCode ensures OAuth
// credentials and top-level authorization codes are masked while nested JSON
// error.code values used by refresh classifiers remain intact.
func TestFormatErrorBody_RedactsSecretsAndPreservesNestedErrorCode(t *testing.T) {
	t.Parallel()

	openAIErr := []byte(`{"error":{"code":"refresh_token_reused","message":"bad token"},"access_token":"at-secret","refresh_token":"rt-secret","code":"auth-code-secret"}`)
	formatted := FormatErrorBody(openAIErr, 0)
	require.Contains(t, formatted, `"code":"refresh_token_reused"`)
	require.Contains(t, formatted, `"code":"***"`)
	require.NotContains(t, formatted, "at-secret")
	require.NotContains(t, formatted, "rt-secret")
	require.NotContains(t, formatted, "auth-code-secret")

	googleErr := []byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","message":"denied"}}`)
	require.Contains(t, FormatErrorBody(googleErr, 0), `"code":403`)

	// Overlong or whitespace-bearing nested error.code values stay masked.
	unsafeCode := []byte(`{"error":{"code":"secret with spaces","message":"denied"}}`)
	unsafeFormatted := FormatErrorBody(unsafeCode, 0)
	require.NotContains(t, unsafeFormatted, "secret with spaces")
	require.Contains(t, unsafeFormatted, `"code":"***"`)
}

// TestReadErrorBody_TruncatesAndRedacts checks UTF-8 safe truncation and secret
// redaction on oversized plain-text error bodies without consuming the entire
// stream.
func TestReadErrorBody_TruncatesAndRedacts(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("a", 60) + " access_token=super-secret-value " + strings.Repeat("你", 100)
	formatted := ReadErrorBody(strings.NewReader(body), 80)
	require.NotContains(t, formatted, "super-secret-value")
	require.True(t, strings.HasSuffix(formatted, truncatedSuffix))

	// A huge body exceeding maxErrorRedactBytes still finishes boundedly.
	huge := io.MultiReader(strings.NewReader(`{"error":"`), io.LimitReader(strings.NewReader(strings.Repeat("x", maxErrorRedactBytes*2)), maxErrorRedactBytes*2), strings.NewReader(`"}`))
	hugeFormatted := ReadErrorBody(huge, 128)
	require.True(t, strings.HasSuffix(hugeFormatted, truncatedSuffix))
	require.LessOrEqual(t, len(hugeFormatted), 128+len(truncatedSuffix))
}

package openai

import (
	"bufio"
	"errors"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
)

// response_buffered_test.go verifies NewCompatSSEScanner line framing, error
// retention, overflow behavior, and 64 KiB buffer pool reuse.

type errAfterReader struct {
	data string // payload returned before err
	err  error  // terminal non-EOF error
	done bool   // whether data has already been emitted
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	return n, nil
}

// TestNewCompatSSEScannerFramingAndErrors checks LF/CRLF splitting, trailing
// lines without a final newline, non-EOF error preservation, and ErrTooLong.
func TestNewCompatSSEScannerFramingAndErrors(t *testing.T) {
	s := NewCompatSSEScanner(strings.NewReader("first\r\nsecond\n\nlast"), 1024)
	var lines []string
	for s.Scan() {
		lines = append(lines, s.Text())
	}
	require.NoError(t, s.Err())
	require.Equal(t, []string{"first", "second", "", "last"}, lines)
	require.False(t, s.Scan())
	require.NoError(t, s.Err())

	empty := NewCompatSSEScanner(strings.NewReader(""), 1024)
	require.False(t, empty.Scan())
	require.NoError(t, empty.Err())

	wantErr := errors.New("connection reset")
	failing := NewCompatSSEScanner(&errAfterReader{data: "before\n", err: wantErr}, 1024)
	require.True(t, failing.Scan())
	require.Equal(t, "before", failing.Text())
	require.False(t, failing.Scan())
	require.ErrorIs(t, failing.Err(), wantErr)
	require.False(t, failing.Scan())
	require.ErrorIs(t, failing.Err(), wantErr)

	tooLong := NewCompatSSEScanner(strings.NewReader(strings.Repeat("x", httpclient.SSEScannerBuf64KSize+32)+"\n"), httpclient.SSEScannerBuf64KSize)
	require.False(t, tooLong.Scan())
	require.ErrorIs(t, tooLong.Err(), bufio.ErrTooLong)
}

// TestNewCompatSSEScannerReusesPool verifies that NewCompatSSEScanner draws
// from httpclient.SSEScannerBuf64KPool and returns the buffer on clean EOF.
func TestNewCompatSSEScannerReusesPool(t *testing.T) {
	seeded := new(httpclient.SSEScannerBuf64K)
	httpclient.PutSSEScannerBuf64K(seeded)

	reused := false
	for range 8 {
		s := NewCompatSSEScanner(strings.NewReader("hello\n"), 128*1024)
		require.True(t, s.Scan())
		tok := s.Bytes()
		if len(tok) > 0 && unsafe.SliceData(tok) == &seeded[0] {
			reused = true
		}
		require.False(t, s.Scan())
		require.NoError(t, s.Err())
		if reused {
			break
		}
	}
	require.True(t, reused, "expected scanner to borrow seeded pooled 64 KiB buffer")
}

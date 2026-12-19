package creative

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// execution_values_test.go verifies one-image delivery deduplication,
// index normalization, and size-limit enforcement for normalizeCreativeOutputs.

// TestNormalizeCreativeOutputs supplies duplicate bytes, distinct images,
// oversized bytes, and an empty list. It checks the single retained image and
// zero index, plus failure and retry classification for oversized output.
func TestNormalizeCreativeOutputs(t *testing.T) {
	// Equal SHA-256 hashes identify duplicate image bytes.
	outputs, err := normalizeCreativeOutputs([]CreativeOutput{
		{Index: 0, Bytes: []byte("same"), Mime: "image/png"},
		{Index: 1, Bytes: []byte("same"), Mime: "image/png"},
		{Index: 2, Bytes: []byte("other"), Mime: "image/png"},
	}, CreativeMaxOutputBytes)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, []byte("same"), outputs[0].Bytes)

	// Multiple upstream images are reduced to one with index zero.
	outputs, err = normalizeCreativeOutputs([]CreativeOutput{
		{Index: 0, Bytes: []byte("a"), Mime: "image/png"},
		{Index: 1, Bytes: []byte("b"), Mime: "image/png"},
		{Index: 2, Bytes: []byte("c"), Mime: "image/png"},
	}, CreativeMaxOutputBytes)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, 0, outputs[0].Index)

	// Allocate one byte beyond the execution image cap so this case checks
	// rejection at the limit, independently of decoding or provider response syntax.
	big := make([]byte, CreativeMaxOutputBytes+1)
	_, err = normalizeCreativeOutputs([]CreativeOutput{{Index: 0, Bytes: big, Mime: "image/png"}}, CreativeMaxOutputBytes)
	require.Error(t, err)
	require.False(t, IsRetryableCreativeError(err))

	// Empty output fails normalization.
	_, err = normalizeCreativeOutputs(nil, CreativeMaxOutputBytes)
	require.Error(t, err)
}

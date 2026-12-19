package creative

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
)

// execution_values_test.go verifies one-image delivery deduplication,
// index normalization, and size-limit enforcement for normalizeCreativeOutputs.

// TestNormalizeCreativeOutputs supplies duplicate bytes, distinct images,
// oversized bytes, and an empty list. It checks the single retained image and
// zero index, plus failure and retry classification for oversized output.
func TestNormalizeCreativeOutputs(t *testing.T) {
	// Equal SHA-256 hashes identify duplicate image bytes.
	outputs, err := normalizeCreativeOutputs([]images.Output{
		{Index: 0, Bytes: []byte("same"), Mime: "image/png"},
		{Index: 1, Bytes: []byte("same"), Mime: "image/png"},
		{Index: 2, Bytes: []byte("other"), Mime: "image/png"},
	}, protocol.DefaultImageOutputBytes)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, []byte("same"), outputs[0].Bytes)

	// Multiple upstream images are reduced to one with index zero.
	outputs, err = normalizeCreativeOutputs([]images.Output{
		{Index: 0, Bytes: []byte("a"), Mime: "image/png"},
		{Index: 1, Bytes: []byte("b"), Mime: "image/png"},
		{Index: 2, Bytes: []byte("c"), Mime: "image/png"},
	}, protocol.DefaultImageOutputBytes)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, 0, outputs[0].Index)

	// Allocate one byte beyond the execution image cap so this case checks
	// rejection at the limit, independently of decoding or provider response syntax.
	big := make([]byte, protocol.DefaultImageOutputBytes+1)
	_, err = normalizeCreativeOutputs([]images.Output{{Index: 0, Bytes: big, Mime: "image/png"}}, protocol.DefaultImageOutputBytes)
	require.Error(t, err)
	require.False(t, image.IsRetryableError(err))

	// Empty output fails normalization.
	_, err = normalizeCreativeOutputs(nil, protocol.DefaultImageOutputBytes)
	require.Error(t, err)
}

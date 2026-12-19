package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// deepseek_tools_handler_test.go checks multipart upload classification for
// standalone DeepSeek tool endpoints.

// TestDeepSeekToolIsMultipart verifies that only OCR and ASR protocols accept
// bounded multipart uploads while JSON-based DeepSeek tools do not.
func TestDeepSeekToolIsMultipart(t *testing.T) {
	for _, id := range []protocol.ProtocolID{protocol.ProtocolDeepSeekOCR, protocol.ProtocolDeepSeekASR} {
		require.True(t, deepSeekToolIsMultipart(id))
	}
	for _, id := range []protocol.ProtocolID{protocol.ProtocolDeepSeekTTS, protocol.ProtocolDeepSeekSearch, protocol.ProtocolDeepSeekFetch} {
		require.False(t, deepSeekToolIsMultipart(id))
	}
}

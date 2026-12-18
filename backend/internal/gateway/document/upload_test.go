package document

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

func TestUploadFor(t *testing.T) {
	for _, id := range []protocol.ProtocolID{protocol.ProtocolDeepSeekOCR, protocol.ProtocolDeepSeekASR} {
		policy := UploadFor(id)
		require.True(t, policy.Multipart())
		require.Equal(t, int64(104<<20), policy.BodyLimit())
	}
	for _, id := range []protocol.ProtocolID{protocol.ProtocolDeepSeekTTS, protocol.ProtocolDeepSeekSearch, protocol.ProtocolDeepSeekFetch} {
		require.False(t, UploadFor(id).Multipart())
		require.Zero(t, UploadFor(id).BodyLimit())
	}
}

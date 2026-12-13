package openai

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAudioContainerEstimates builds one second of metadata for each supported
// container. Timing must come from bounded headers or the final Ogg granule,
// without a full audio decoder or an assumed compression ratio.
func TestAudioContainerEstimates(t *testing.T) {
	wav := make([]byte, 16044)
	copy(wav, "RIFF")
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint32(wav[28:], 16000)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], 16000)
	mp3 := make([]byte, 16000)
	// A 128 kbps MPEG-1 layer III frame at 44.1 kHz occupies 417 unpadded bytes.
	for i := 0; i+4 <= len(mp3); i += 417 {
		copy(mp3[i:], []byte{0xff, 0xfb, 0x90, 0})
	}
	mp4 := make([]byte, 36)
	binary.BigEndian.PutUint32(mp4, 36)
	copy(mp4[4:], "moov")
	binary.BigEndian.PutUint32(mp4[8:], 28)
	copy(mp4[12:], "mvhd")
	binary.BigEndian.PutUint32(mp4[28:], 1000)
	binary.BigEndian.PutUint32(mp4[32:], 1000)
	// WebM Segment Info uses millisecond ticks when TimestampScale is absent.
	webm := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x80, 0x15, 0x49, 0xa9, 0x66, 0x87, 0x44, 0x89, 0x84, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(webm[13:], math.Float32bits(1000))
	ogg := make([]byte, 80)
	copy(ogg, "OggS")
	copy(ogg[28:], "OpusHead")
	copy(ogg[53:], "OggS")
	ogg[58] = 4
	binary.LittleEndian.PutUint64(ogg[59:], 48000)
	for mime, data := range map[string][]byte{"audio/wav": wav, "audio/mpeg": mp3, "audio/mp4": mp4, "audio/webm": webm, "audio/ogg": ogg} {
		t.Run(mime, func(t *testing.T) {
			clip := InlineAudio{MIME: mime, Data: base64.StdEncoding.EncodeToString(data)}
			billable, reason := clip.Tokens(BillableAudioRate)
			require.Empty(t, reason)
			require.Equal(t, 20, billable)
			contextTokens, reason := clip.Tokens(ContextAudioRate)
			require.Empty(t, reason)
			require.Equal(t, 10, contextTokens)
			// Every truncated header must return control without trusting a claimed
			// size or allocating any storage proportional to that unverified length.
			for i := range min(len(data), 48) {
				clip.Data = base64.StdEncoding.EncodeToString(data[:i])
				count, _ := clip.Tokens(ContextAudioRate)
				require.Positive(t, count)
			}
		})
	}
}

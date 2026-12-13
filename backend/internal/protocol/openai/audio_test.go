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

// TestAudioUnpaddedAndTailContainerEstimates verifies unpadded base64 payloads
// across short and multi-window Ogg Opus and non-faststart MP4 v1 containers,
// along with codec-parameterized data URL media types.
func TestAudioUnpaddedAndTailContainerEstimates(t *testing.T) {
	// Short unpadded Ogg (79 bytes -> 106 base64 chars, len%4 == 2) exercises
	// RawStdEncoding decoding when padding characters are omitted.
	shortOgg := make([]byte, 79)
	copy(shortOgg, "OggS")
	copy(shortOgg[28:], "OpusHead")
	copy(shortOgg[52:], "OggS")
	shortOgg[57] = 4
	binary.LittleEndian.PutUint64(shortOgg[58:], 96000)

	shortData := base64.RawStdEncoding.EncodeToString(shortOgg)
	require.Equal(t, 2, len(shortData)%4)
	parsedShort, err := DecodeAudioPart([]byte(`{"type":"input_audio","audio_url":"data:AUDIO/OGG;codecs=opus;base64,` + shortData + `","format":{"type":"audio/ogg"}}`))
	require.NoError(t, err)
	require.Equal(t, "audio/ogg", parsedShort.MIME)
	tokens, reason := parsedShort.Tokens(ContextAudioRate)
	require.Empty(t, reason)
	require.Equal(t, 20, tokens)

	// Long unpadded Ogg (>48 KiB with len(raw)%4 == 2) exercises 4-char quantum
	// alignment when slicing the terminal metadata window.
	longOgg := make([]byte, 60001)
	copy(longOgg, "OggS")
	copy(longOgg[28:], "OpusHead")
	tailPos := len(longOgg) - 40
	copy(longOgg[tailPos:], "OggS")
	longOgg[tailPos+5] = 4
	binary.LittleEndian.PutUint64(longOgg[tailPos+6:], 144000)
	longOggClip := InlineAudio{MIME: "audio/ogg", Data: base64.RawStdEncoding.EncodeToString(longOgg)}
	require.Equal(t, 2, len(longOggClip.Data)%4)
	tokens, reason = longOggClip.Tokens(BillableAudioRate)
	require.Empty(t, reason)
	require.Equal(t, 60, tokens)

	// Non-faststart MP4 (>48 KiB mdat before trailing moov with udta + mvhd v1)
	// exercises tail moov discovery, child-box traversal, and 64-bit durations.
	mdatSize := 55000
	udtaSize := 12
	mvhdSize := 40
	moovSize := 8 + udtaSize + mvhdSize
	mp4Tail := make([]byte, 16+mdatSize+moovSize+1)
	// Leading ftyp box (16 bytes) and mdat box (55000 bytes).
	binary.BigEndian.PutUint32(mp4Tail[0:], 16)
	copy(mp4Tail[4:], "ftypM4A ")
	binary.BigEndian.PutUint32(mp4Tail[16:], uint32(mdatSize))
	copy(mp4Tail[20:], "mdat")
	// Trailing moov box containing udta followed by version-1 mvhd (2.5s at 1000 Hz).
	moovStart := 16 + mdatSize
	binary.BigEndian.PutUint32(mp4Tail[moovStart:], uint32(moovSize))
	copy(mp4Tail[moovStart+4:], "moov")
	binary.BigEndian.PutUint32(mp4Tail[moovStart+8:], uint32(udtaSize))
	copy(mp4Tail[moovStart+12:], "udta")
	mvhdStart := moovStart + 8 + udtaSize
	binary.BigEndian.PutUint32(mp4Tail[mvhdStart:], uint32(mvhdSize))
	copy(mp4Tail[mvhdStart+4:], "mvhd")
	mp4Tail[mvhdStart+8] = 1
	binary.BigEndian.PutUint32(mp4Tail[mvhdStart+28:], 1000)
	binary.BigEndian.PutUint64(mp4Tail[mvhdStart+32:], 2500)

	mp4Clip := InlineAudio{MIME: "audio/mp4", Data: base64.RawStdEncoding.EncodeToString(mp4Tail[:moovStart+moovSize])}
	tokens, reason = mp4Clip.Tokens(BillableAudioRate)
	require.Empty(t, reason)
	require.Equal(t, 50, tokens)
}

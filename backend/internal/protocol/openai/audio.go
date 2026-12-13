package openai

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// audio.go validates inline Responses audio and estimates its duration for
// context sizing and admission. Neither estimate contributes to settlement.
// Each recording uses a data URL, including clips returned by a client video
// tool. The caller owns the original JSON until the view is discarded.
//
// PCM duration follows from sample count. Containers expose metadata near
// the beginning or end of the stream. Inspecting bounded windows avoids
// decoding a whole recording or trusting a declared chunk size as an
// allocation length. Missing or unusable metadata selects a fixed allowance
// instead of turning a cost estimate into an admission failure.

// These limits bound the encoded request, metadata inspection and the estimate
// when no usable duration is present in the inspected media.
const (
	ContextAudioRate    = 10       // context tokens per second
	BillableAudioRate   = 20       // estimated chargeable tokens per second
	MaxAudioURLBytes    = 50 << 20 // includes the data URL prefix
	audioMetadataWindow = 48 << 10 // maximum decoded metadata window
	InlineMediaTokens   = 1000     // fallback per inline media item
)

// InlineAudio describes a borrowed, base64-encoded Responses recording.
type InlineAudio struct {
	MIME       string // normalized container media type
	Data       string // base64 payload without prefix
	SampleRate int    // Hz for mono PCM
}

// DecodeAudioPart parses an input_audio block for the protocol codec. The
// returned strings may reference raw, which must remain immutable until the
// caller finishes reading the recording.
func DecodeAudioPart(raw []byte) (InlineAudio, error) {
	return ParseInlineAudio(wirejson.ParseView(raw))
}

// ParseInlineAudio validates a data URL without materializing decoded samples.
// Clients may supply exactly one source. File IDs require an ownership service
// and remote URLs are outside the Responses audio contract.
func ParseInlineAudio(part gjson.Result) (InlineAudio, error) {
	if part.Get("file_id").Exists() {
		return InlineAudio{}, errors.New("audio file_id is unsupported, use an inline audio_url")
	}
	if part.Get("input_audio").Exists() {
		return InlineAudio{}, errors.New("input_audio cannot combine inline and legacy sources")
	}
	url := part.Get("audio_url").String()
	if len(url) > MaxAudioURLBytes {
		return InlineAudio{}, errors.New("audio_url exceeds 50 MiB")
	}
	prefix, data, ok := strings.Cut(url, ";base64,")
	mime, inline := strings.CutPrefix(prefix, "data:")
	if !ok || !inline || !validAudioBase64(data) {
		return InlineAudio{}, errors.New("audio_url requires a base64 audio data URL")
	}
	clip := InlineAudio{MIME: mime, Data: data}
	switch mime {
	case "audio/pcm":
		rate := part.Get("format.sample_rate")
		if part.Get("format.type").String() != mime || rate.Type != gjson.Number || rate.Float() != float64(rate.Int()) || rate.Int() < 8000 || rate.Int() > 48000 {
			return InlineAudio{}, errors.New("audio/pcm requires format.type audio/pcm and an integer sample_rate from 8000 to 48000")
		}
		clip.SampleRate = int(rate.Int())
		// Signed mono PCM has two bytes per sample. Its byte length also gives
		// an exact duration without transcoding or reading individual samples.
		if size := clip.size(); size%2 != 0 || size > 2*clip.SampleRate*1200 {
			return InlineAudio{}, errors.New("audio/pcm requires complete 16-bit samples and at most 20 minutes")
		}
	case "audio/wav", "audio/mpeg", "audio/mp4", "audio/webm", "audio/ogg":
		if format := part.Get("format.type"); format.Exists() && format.String() != mime {
			return InlineAudio{}, errors.New("audio format does not match audio_url")
		}
	default:
		return InlineAudio{}, errors.New("unsupported audio_url media type")
	}
	return clip, nil
}

// validAudioBase64 checks the alphabet and final quantum of a standard
// padded or unpadded data URL. It avoids a second full-size decoded buffer.
func validAudioBase64(data string) bool {
	raw := strings.TrimRight(data, "=")
	if len(raw) < 2 || len(raw)%4 == 1 || len(data)-len(raw) > 2 || (len(raw) != len(data) && len(data)%4 != 0) {
		return false
	}
	for i := range len(raw) {
		c := raw[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
			continue
		}
		return false
	}
	return true
}

// size returns the decoded byte count without allocating a sample buffer.
func (a InlineAudio) size() int {
	return base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(a.Data, "=")))
}

// Tokens estimates one clip at the caller's requested tokens per second.
// A nonempty reason identifies the bounded fallback for observability. The
// estimate rounds up partial tokens and never substitutes for provider usage.
func (a InlineAudio) Tokens(perSecond int) (int, string) {
	seconds := a.seconds()
	if !(seconds > 0 && seconds <= 1200) {
		return InlineMediaTokens, "duration_unavailable"
	}
	return int(math.Ceil(seconds * float64(perSecond))), ""
}

// seconds returns zero when metadata is absent or incomplete. PCM, WAV and
// MPEG headers give byte rates, while Ogg Opus uses the final granule at
// 48 kHz. No decoder runs on the request path.
func (a InlineAudio) seconds() float64 {
	if a.SampleRate > 0 {
		return float64(a.size()) / float64(2*a.SampleRate)
	}
	if a.MIME == "" {
		return 0
	}
	// Bound the read to a whole number of base64 quanta so truncated prefixes
	// never require padding or allocation proportional to the entire recording.
	prefix := a.Data[:min(len(a.Data), base64.StdEncoding.EncodedLen(audioMetadataWindow))]
	head, err := base64.StdEncoding.DecodeString(prefix)
	if err != nil {
		return 0
	}
	switch a.MIME {
	case "audio/wav":
		return waveDuration(head, a.size())
	case "audio/mpeg":
		return mpegDuration(head, a.size())
	case "audio/mp4":
		return movieDuration(head)
	case "audio/webm":
		return webmDuration(head)
	case "audio/ogg":
		if len(head) < 12 || string(head[:4]) != "OggS" || !strings.Contains(string(head), "OpusHead") {
			return 0
		}
		// Only a complete terminal page supplies the duration for this stream.
		// An intermediate granule underestimates long or truncated recordings.
		tail, err := base64.StdEncoding.DecodeString(a.Data[max(0, len(a.Data)-base64.StdEncoding.EncodedLen(audioMetadataWindow)):])
		if err != nil {
			return 0
		}
		start := strings.LastIndex(string(tail), "OggS")
		if start >= 0 && len(tail)-start >= 27 && tail[start+5]&4 != 0 {
			return float64(binary.LittleEndian.Uint64(tail[start+6:])) / 48000
		}
	}
	return 0
}

// waveDuration reads byte rate and data length from aligned RIFF chunks.
// An incomplete metadata window, missing format or impossible length yields
// zero so the caller uses its fallback.
func waveDuration(data []byte, size int) float64 {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0
	}
	rate := 0
	for i := 12; i+8 <= len(data); {
		length := int(binary.LittleEndian.Uint32(data[i+4:]))
		tag := string(data[i : i+4])
		i += 8
		if length < 0 || length > size-i {
			return 0
		}
		if tag == "data" && rate > 0 {
			return float64(length) / float64(rate)
		}
		if length > len(data)-i {
			return 0
		}
		if tag == "fmt " && length >= 16 {
			rate = int(binary.LittleEndian.Uint32(data[i+8:]))
		}
		i += length + length%2
	}
	return 0
}

// mpegDuration uses an MPEG-1 Layer III frame count or a consistent bit rate.
// Skip the optional ID3 header and avoid extrapolating a single variable-rate
// frame when the stream metadata is incomplete.
func mpegDuration(data []byte, size int) float64 {
	start := 0
	if len(data) >= 10 && string(data[:3]) == "ID3" {
		// ID3 sizes use four seven-bit bytes and exclude the ten-byte header.
		for _, b := range data[6:10] {
			if b > 127 {
				return 0
			}
			start = start*128 + int(b)
		}
		start += 10
	}
	if start+4 > len(data) || data[start] != 255 || data[start+1]&254 != 250 {
		return 0
	}
	frame := data[start:]
	rate := [4]int{44100, 48000, 32000, 0}[frame[2]>>2&3]
	kbps := [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}[frame[2]>>4]
	if rate == 0 || kbps == 0 {
		return 0
	}
	// Xing follows the channel-dependent side information. The frame count
	// measures variable-rate recordings without scanning every compressed frame.
	offset := 36
	if frame[3]>>6 == 3 {
		offset = 21
	}
	if len(frame) >= offset+12 && (string(frame[offset:offset+4]) == "Xing" || string(frame[offset:offset+4]) == "Info") {
		if frame[offset+7]&1 == 0 {
			return 0
		}
		return float64(binary.BigEndian.Uint32(frame[offset+8:])) * 1152 / float64(rate)
	}
	next := 144000*kbps/rate + int(frame[2]>>1&1)
	if next+4 > len(frame) || frame[next] != 255 || frame[next+1] != frame[1] || frame[next+2]&252 != frame[2]&252 {
		return 0
	}
	return float64(size-start) * 8 / float64(kbps*1000)
}

// movieDuration reads the movie timescale and duration from the first moov
// box. Unsupported or truncated box layouts return zero without advancing
// past the input window.
func movieDuration(data []byte) float64 {
	for len(data) >= 8 {
		size := int(binary.BigEndian.Uint32(data))
		if size < 8 {
			return 0
		}
		if string(data[4:8]) == "moov" {
			data = data[8:min(size, len(data))]
			break
		}
		if size > len(data) {
			return 0
		}
		data = data[size:]
	}
	if len(data) < 28 || string(data[4:8]) != "mvhd" {
		return 0
	}
	rate := binary.BigEndian.Uint32(data[20:])
	if rate == 0 || data[8] != 0 {
		return 0
	}
	return float64(binary.BigEndian.Uint32(data[24:])) / float64(rate)
}

// webmDuration reads Segment Info from the metadata prefix. WebM stores a
// floating duration in segment ticks whose default scale is one millisecond.
// A missing or unbounded Info element cannot establish a useful estimate.
func webmDuration(data []byte) float64 {
	if !bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return 0
	}
	// Locate the Segment Info element within the bounded prefix. Only its
	// children can define the duration and timestamp scale used by this clip.
	index := bytes.Index(data, []byte{0x15, 0x49, 0xa9, 0x66})
	if index < 0 {
		return 0
	}
	info, _ := ebmlPayload(data[index+4:])
	scale := uint64(1000000)
	var duration float64
	for len(info) > 1 {
		// Element IDs retain their leading marker bit, unlike the variable-width
		// size that follows. Stop on malformed headers rather than guessing alignment.
		width := 1
		for width <= 4 && info[0]&(0x80>>(width-1)) == 0 {
			width++
		}
		if width > 4 || width >= len(info) {
			return 0
		}
		id := string(info[:width])
		value, rest := ebmlPayload(info[width:])
		if value == nil {
			return 0
		}
		switch id {
		case "\x2a\xd7\xb1":
			if len(value) > 8 {
				return 0
			}
			scale = 0
			for _, b := range value {
				scale = scale<<8 | uint64(b)
			}
		case "\x44\x89":
			switch len(value) {
			case 4:
				duration = float64(math.Float32frombits(binary.BigEndian.Uint32(value)))
			case 8:
				duration = math.Float64frombits(binary.BigEndian.Uint64(value))
			}
		}
		info = rest
	}
	// Matroska TimestampScale expresses each segment tick in nanoseconds.
	return duration * float64(scale) / 1e9
}

// ebmlPayload splits a size-prefixed EBML value and its remaining siblings.
// The supplied window is a hard bound. Invalid or incomplete lengths return
// nil slices without allocating from an untrusted size.
func ebmlPayload(data []byte) ([]byte, []byte) {
	if len(data) == 0 || data[0] == 0 {
		return nil, nil
	}
	marker := byte(0x80)
	width := 1
	for data[0]&marker == 0 {
		width++
		marker >>= 1
	}
	if width > len(data) {
		return nil, nil
	}
	size := uint64(data[0] ^ marker)
	for _, b := range data[1:width] {
		size = size<<8 | uint64(b)
	}
	if size > uint64(len(data)-width) {
		return nil, nil
	}
	end := width + int(size)
	return data[width:end], data[end:]
}

// VisitAudio scans validated message arrays and client video results for
// audio. The callback receives the location of the encoded JSON value in
// the original request and a borrowed recording. Offsets remain relative to
// the request when callers pass a child result from wirejson.ParseView.
//
// Admission replaces each existing binary allowance at its exact location.
// Local counting instead adds context tokens for only the recognized items,
// avoiding tokenization of long base64 strings inside video tool results.
func VisitAudio(items gjson.Result, visit func(int, InlineAudio)) {
	if !items.IsArray() {
		return
	}
	parts := func(content gjson.Result) {
		if !content.IsArray() {
			return
		}
		content.ForEach(func(_, part gjson.Result) bool {
			if part.Get("type").String() != "input_audio" {
				return true
			}
			if legacy := part.Get("input_audio"); legacy.IsObject() {
				data := legacy.Get("data")
				mime := legacy.Get("format").String()
				switch mime {
				case "mp3":
					mime = "mpeg"
				case "m4a":
					mime = "mp4"
				}
				visit(data.Index, InlineAudio{MIME: "audio/" + mime, Data: data.String()})
			} else if clip, err := ParseInlineAudio(part); err == nil {
				visit(part.Get("audio_url").Index, clip)
			}
			return true
		})
	}
	items.ForEach(func(_, item gjson.Result) bool {
		parts(item.Get("content"))
		switch item.Get("type").String() {
		case "video_read_call_output":
			audio := item.Get("output.audio")
			if audio.IsObject() {
				if clip, err := ParseInlineAudio(audio); err == nil {
					visit(audio.Get("audio_url").Index, clip)
				}
			}
		case "function_call_output", "custom_tool_call_output":
			parts(item.Get("output"))
		}
		return true
	})
}

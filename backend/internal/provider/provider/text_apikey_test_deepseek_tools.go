package provider

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// text_apikey_test_deepseek_tools.go builds and executes standalone DeepSeek
// Search, Fetch, OCR, TTS, and ASR connection probes through NativeProtocolTest.
// Each probe reuses deepseek.ToolExecutor so administrator tests validate the
// same URL resolution, multipart or JSON framing, and response verification as
// gateway traffic while emitting image, audio and text previews.

const (
	// Request and display the same number of search hits even if a relay overdelivers.
	searchPreviewLimit = 3

	// maxDeepSeekToolTestUploadBytes bounds base64-decoded administrator test
	// uploads so manual connection probes remain lightweight in memory.
	maxDeepSeekToolTestUploadBytes = 10 << 20 // 10 MiB decoded upload cap

	// defaultASRTestSampleRate and defaultASRTestSamples define the 0.5-second
	// 16 kHz mono PCM WAV synthesized when no audio file is uploaded for ASR.
	defaultASRTestSampleRate = 16000 // 16 kHz mono PCM sample rate
	defaultASRTestSamples    = 8000  // 0.5 seconds at 16 kHz
)

// hasEnabledTextProtocol reports whether enabled contains any text-inference
// protocol (Chat Completions, Anthropic Messages, or OpenAI Responses).
func hasEnabledTextProtocol(enabled []protocol.ProtocolID) bool {
	for _, wire := range []protocol.ProtocolID{
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
	} {
		if slices.Contains(enabled, wire) {
			return true
		}
	}
	return false
}

// isDeepSeekToolTestProtocol reports whether proto names one of the five
// standalone DeepSeek tool protocols.
func isDeepSeekToolTestProtocol(proto protocol.ProtocolID) bool {
	_, ok := deepSeekToolKindForProtocol(proto)
	return ok
}

// firstEnabledDeepSeekToolProtocol returns the first standalone DeepSeek tool
// protocol enabled on a tool-only provider in canonical Search, Fetch, OCR,
// TTS, and ASR order. It returns an empty ID with false when none are enabled.
func firstEnabledDeepSeekToolProtocol(enabled []protocol.ProtocolID) (protocol.ProtocolID, bool) {
	for _, proto := range []protocol.ProtocolID{
		protocol.ProtocolDeepSeekSearch,
		protocol.ProtocolDeepSeekFetch,
		protocol.ProtocolDeepSeekOCR,
		protocol.ProtocolDeepSeekTTS,
		protocol.ProtocolDeepSeekASR,
	} {
		if slices.Contains(enabled, proto) {
			return proto, true
		}
	}
	return "", false
}

// deepSeekToolKindForProtocol maps a gateway protocol ID to its corresponding
// standalone DeepSeek ToolKind. Non-tool protocol IDs return an empty kind with
// false so callers can keep text inference on the standard executor path.
func deepSeekToolKindForProtocol(proto protocol.ProtocolID) (deepseek.ToolKind, bool) {
	switch proto {
	case protocol.ProtocolDeepSeekSearch:
		return deepseek.ToolSearch, true
	case protocol.ProtocolDeepSeekFetch:
		return deepseek.ToolFetch, true
	case protocol.ProtocolDeepSeekOCR:
		return deepseek.ToolOCR, true
	case protocol.ProtocolDeepSeekTTS:
		return deepseek.ToolTTS, true
	case protocol.ProtocolDeepSeekASR:
		return deepseek.ToolASR, true
	default:
		return "", false
	}
}

// executeDeepSeekTool prepares a standalone DeepSeek tool probe payload,
// executes it through deepseek.ToolExecutor, and streams structured text or
// audio preview events to c. Automatic scheduled runs skip providers that have
// reached their local spending limit, and HTTP 401 failures record provider
// authentication error state when Store is configured.
func (s *NativeProtocolTest) executeDeepSeekTool(
	c *TestRun,
	value *providercore.Record,
	prompt string,
	authToken string,
	kind deepseek.ToolKind,
) error {
	output := TestStreamOutput{}
	if c.Automatic && value.IsAPIKeyOrBedrock() && value.IsQuotaExceeded() {
		return output.Error(c, "automatic model request skipped: provider spending limit reached")
	}
	rawBase := (providercore.ProtocolTarget{Record: value, Protocol: kind.ProtocolID()}).BaseURL()
	baseURL := rawBase
	if s.ValidateURL != nil {
		var err error
		baseURL, err = s.ValidateURL(rawBase)
		if err != nil {
			return output.Error(c, fmt.Sprintf("Invalid DeepSeek tool base URL: %s", err.Error()))
		}
	}
	prepared, err := buildDeepSeekToolTestRequest(kind, prompt, c.DeepSeekTool)
	if err != nil {
		return output.Error(c, err.Error())
	}

	endpointURL := deepseek.ToolEndpointURL(baseURL, kind)
	output.SendEvent(c, providercore.TestEvent{
		Type: "status",
		Text: "Testing DeepSeek " + string(kind) + " endpoint through native " + kind.EndpointPath(),
	})

	reqCtx := c.Context
	if scope, ok := usage.SystemRequestFromContext(reqCtx); ok {
		scope.RequestedModel = kind.LogicalModel()
		scope.MappedModel = kind.LogicalModel()
		reqCtx = usage.WithSystemRequest(reqCtx, scope)
	}

	target := &deepseek.ToolTarget{
		ProviderID:        value.ID,
		URL:               endpointURL,
		Token:             authToken,
		ContentType:       prepared.ContentType,
		Accept:            prepared.Accept,
		RequestedTTSChars: prepared.RequestedTTSChars,
		ApplyHeaders: func(h http.Header) {
			if ua := strings.TrimSpace(c.GetHeader("User-Agent")); ua != "" {
				h.Set("User-Agent", ua)
			}
			ApplyProviderHeaderOverrides(value, h)
		},
		Do: func(req *http.Request) (*http.Response, error) {
			return s.send(req, value)
		},
	}

	result, execErr := (deepseek.ToolExecutor{}).Execute(reqCtx, kind, target, prepared.Body, nil)
	if execErr != nil {
		if c.Context.Err() != nil {
			return c.Context.Err()
		}
		if httpErr, isHTTP := errors.AsType[*deepseek.HTTPError](execErr); isHTTP {
			snippet := logredact.TruncateUTF8Value(strings.TrimSpace(string(httpErr.Body)), 512)
			msg := fmt.Sprintf("DeepSeek %s endpoint returned %d", kind, httpErr.Status)
			if snippet != "" {
				msg += ": " + snippet
			}
			if httpErr.Status == http.StatusUnauthorized && s.Store != nil {
				// Best-effort 401 persistence marks the provider unhealthy while still
				// returning the upstream authentication failure to the test caller.
				_ = s.Store.SetError(c.Context, value.ID, msg)
			}
			return output.Error(c, msg)
		}
		return output.Error(c, fmt.Sprintf("DeepSeek %s request failed: %s", kind, execErr.Error()))
	}

	emitDeepSeekToolTestResult(c, kind, result)
	output.SendEvent(c, providercore.TestEvent{
		Type: "status",
		Text: "Verified through native " + kind.EndpointPath(),
	})
	return nil
}

// buildDeepSeekToolTestRequest assembles and validates a JSON or multipart
// probe request for kind using administrator overrides or built-in samples.
// Blank prompts fall back to safe default queries, URLs, or speech text, while
// image search, OCR and ASR synthesize in-memory media when no file is uploaded.
func buildDeepSeekToolTestRequest(
	kind deepseek.ToolKind,
	prompt string,
	custom *providercore.DeepSeekToolTestInput,
) (deepseek.PreparedToolRequest, error) {
	trimmedPrompt := strings.TrimSpace(prompt)
	switch kind {
	case deepseek.ToolSearch:
		return buildDeepSeekSearchProbe(trimmedPrompt, custom)
	case deepseek.ToolFetch:
		if trimmedPrompt == "" || !strings.Contains(trimmedPrompt, "://") {
			trimmedPrompt = "https://api-docs.deepseek.com/"
		}
		raw, err := json.Marshal(map[string]any{"url": trimmedPrompt})
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		return deepseek.PrepareToolRequest(kind, "application/json", raw)
	case deepseek.ToolTTS:
		if trimmedPrompt == "" {
			trimmedPrompt = "你好，世界。"
		}
		voiceID := "stella"
		if custom != nil && strings.TrimSpace(custom.VoiceID) != "" {
			voiceID = strings.TrimSpace(custom.VoiceID)
		}
		raw, err := json.Marshal(map[string]any{"text": trimmedPrompt, "voice_id": voiceID})
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		return deepseek.PrepareToolRequest(kind, "application/json", raw)
	case deepseek.ToolOCR:
		purpose := "rich_layout_recognition"
		if custom != nil && strings.TrimSpace(custom.Purpose) != "" {
			purpose = strings.TrimSpace(custom.Purpose)
		}
		fileName, fileBytes, err := resolveDeepSeekToolUpload(custom, "sample-ocr.png", defaultDeepSeekTestPNG)
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		ct, body, err := encodeDeepSeekMultipart(map[string]string{"purpose": purpose}, fileName, fileBytes)
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		return deepseek.PrepareToolRequest(kind, ct, body)
	case deepseek.ToolASR:
		fileName, fileBytes, err := resolveDeepSeekToolUpload(custom, "sample-asr.wav", defaultDeepSeekASRTestWAV)
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		ct, body, err := encodeDeepSeekMultipart(nil, fileName, fileBytes)
		if err != nil {
			return deepseek.PreparedToolRequest{}, err
		}
		return deepseek.PrepareToolRequest(kind, ct, body)
	default:
		return deepseek.PreparedToolRequest{}, fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
}

// A missing prompt in image-to-image mode must stay absent. A probe without
// either image source uses the same locally generated sample as OCR.
func buildDeepSeekSearchProbe(query string, custom *providercore.DeepSeekToolTestInput) (deepseek.PreparedToolRequest, error) {
	if custom == nil {
		custom = &providercore.DeepSeekToolTestInput{}
	}
	payload := map[string]any{"count": searchPreviewLimit}
	if custom.SearchType != "" {
		payload["type"] = custom.SearchType
	}
	if custom.NeedContent {
		payload["need_content"] = true
	}
	address := strings.TrimSpace(custom.ImageURL)
	hasFile := custom.FileBase64 != "" || custom.FileName != "" || custom.MimeType != ""
	if custom.SearchType == deepseek.SearchImageToImage {
		img := make(map[string]any)
		if address != "" {
			if hasFile {
				return deepseek.PreparedToolRequest{}, errors.New("choose either an image URL or an uploaded file")
			}
			img["url"] = address
		} else {
			_, data, err := resolveDeepSeekToolUpload(custom, "sample-search.png", defaultDeepSeekTestPNG)
			if err != nil {
				return deepseek.PreparedToolRequest{}, err
			}
			img["base64"] = data
		}
		if custom.Region != nil {
			img["region"] = custom.Region
		}
		payload["image"] = img
	} else {
		if address != "" || hasFile || custom.Region != nil {
			return deepseek.PreparedToolRequest{}, errors.New("search images and regions require image_to_image")
		}
		if query == "" {
			query = "DeepSeek"
		}
	}
	if query != "" {
		payload["query"] = query
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return deepseek.PreparedToolRequest{}, err
	}
	return deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", raw)
}

// resolveDeepSeekToolUpload decodes an optional base64 administrator file upload
// or falls back to buildDefault when no custom file was supplied. Data URL
// prefixes are stripped before decoding, and empty or oversized uploads (>10 MiB)
// fail before any upstream request is sent.
func resolveDeepSeekToolUpload(
	custom *providercore.DeepSeekToolTestInput,
	defaultName string,
	buildDefault func() ([]byte, error),
) (string, []byte, error) {
	if custom == nil {
		raw, err := buildDefault()
		return defaultName, raw, err
	}
	encoded := strings.TrimSpace(custom.FileBase64)
	if encoded == "" {
		// Reject explicit 0-byte uploads carrying file metadata instead of masking
		// them with built-in sample media, while allowing purpose-only overrides.
		if strings.TrimSpace(custom.FileName) != "" || strings.TrimSpace(custom.MimeType) != "" {
			return "", nil, errors.New("uploaded test file is empty")
		}
		raw, err := buildDefault()
		return defaultName, raw, err
	}
	if _, after, hasPrefix := strings.Cut(encoded, ","); hasPrefix && strings.HasPrefix(encoded, "data:") {
		encoded = after
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", nil, errors.New("invalid base64 test file upload")
	}
	if len(decoded) == 0 {
		return "", nil, errors.New("uploaded test file is empty")
	}
	if len(decoded) > maxDeepSeekToolTestUploadBytes {
		return "", nil, errors.New("uploaded test file exceeds 10 MB limit")
	}
	name := strings.TrimSpace(custom.FileName)
	if name == "" {
		name = defaultName
	}
	return name, decoded, nil
}

// encodeDeepSeekMultipart builds a multipart/form-data payload containing
// optional form fields and a single file part. It returns the boundary-qualified
// Content-Type header alongside the encoded request bytes.
func encodeDeepSeekMultipart(fields map[string]string, fileName string, fileBytes []byte) (string, []byte, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return "", nil, err
		}
	}
	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		return "", nil, err
	}
	if _, err := part.Write(fileBytes); err != nil {
		return "", nil, err
	}
	if err := writer.Close(); err != nil {
		return "", nil, err
	}
	return writer.FormDataContentType(), buf.Bytes(), nil
}

// defaultDeepSeekTestPNG synthesizes a compact 120x40 high-contrast PNG with
// block glyphs ("OK") on a white background. DeepSeek OCR can parse a valid
// single-page image without bundling external binary fixtures.
func defaultDeepSeekTestPNG() ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 120, 40))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	black := color.RGBA{R: 20, G: 20, B: 20, A: 255}
	for y := range 40 {
		for x := range 120 {
			img.SetRGBA(x, y, white)
		}
	}
	// Draw bold 'O' and 'K' strokes on the white canvas for legibility.
	fillRect := func(x0, y0, x1, y1 int) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				img.SetRGBA(x, y, black)
			}
		}
	}
	fillRect(24, 8, 48, 12)
	fillRect(24, 28, 48, 32)
	fillRect(24, 8, 28, 32)
	fillRect(44, 8, 48, 32)
	fillRect(60, 8, 64, 32)
	for i := range 12 {
		fillRect(64+i, 18-i, 68+i, 22-i)
		fillRect(64+i, 18+i, 68+i, 22+i)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// defaultDeepSeekASRTestWAV synthesizes a valid 0.5-second 16 kHz 16-bit mono
// PCM WAV containing a gentle 440 Hz tone. ASR endpoint connectivity probes can
// submit valid RIFF WAVE audio when no custom sample is uploaded.
func defaultDeepSeekASRTestWAV() ([]byte, error) {
	dataSize := uint32(defaultASRTestSamples * 2)
	var buf bytes.Buffer
	buf.Grow(int(44 + dataSize))
	_, _ = buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, 36+dataSize)
	_, _ = buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(defaultASRTestSampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(defaultASRTestSampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	_, _ = buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	for i := range defaultASRTestSamples {
		// Scale a 440 Hz sine wave to moderate 16-bit PCM amplitude.
		sample := int16(4000 * math.Sin(2*math.Pi*440*float64(i)/float64(defaultASRTestSampleRate)))
		_ = binary.Write(&buf, binary.LittleEndian, sample)
	}
	return buf.Bytes(), nil
}

// emitDeepSeekToolTestResult emits a base64 audio playback event plus byte and
// character summary for TTS. Search, Fetch, OCR, and ASR emit a pretty-printed
// JSON content preview truncated to 4,000 bytes. Search may also emit images.
func emitDeepSeekToolTestResult(c *TestRun, kind deepseek.ToolKind, result deepseek.ToolResult) {
	output := TestStreamOutput{}
	if kind == deepseek.ToolTTS {
		mimeType := strings.TrimSpace(result.UpstreamHeaders.Get("Content-Type"))
		if mimeType == "" {
			mimeType = "audio/wav"
		}
		if semi, _, found := strings.Cut(mimeType, ";"); found {
			mimeType = strings.TrimSpace(semi)
		}
		if len(result.MediaBody) > 0 {
			dataURL := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(result.MediaBody)
			output.SendEvent(c, providercore.TestEvent{
				Type:     "audio",
				AudioURL: dataURL,
				MimeType: mimeType,
			})
		}
		output.SendEvent(c, providercore.TestEvent{
			Type: "content",
			Text: fmt.Sprintf("TTS audio synthesized (%d bytes, %d characters, %s).", len(result.MediaBody), result.TTSChars, mimeType),
		})
		return
	}

	if kind == deepseek.ToolSearch {
		emitSearchPreviews(c, result.MediaBody)
	}

	var pretty bytes.Buffer
	var text string
	// Cap preview text at 4,000 UTF-8 bytes so large crawled pages do not bloat SSE events.
	if len(result.MediaBody) > 0 && json.Indent(&pretty, result.MediaBody, "", "  ") == nil {
		text = logredact.TruncateUTF8Value(pretty.String(), 4000)
	} else {
		text = logredact.TruncateUTF8Value(strings.TrimSpace(string(result.MediaBody)), 4000)
	}
	if text == "" {
		text = fmt.Sprintf("DeepSeek %s completed with HTTP 200.", kind)
	}
	output.SendEvent(c, providercore.TestEvent{
		Type: "content",
		Text: text,
	})
}

// Only opaque HTTPS links from the image service are eligible for previews.
// Source pages and origin URLs remain in the JSON preview and are never fetched.
func emitSearchPreviews(c *TestRun, raw []byte) {
	var response struct {
		Type    string `json:"type"`
		Results []struct {
			Image struct {
				URL       string `json:"url"`
				Thumbnail string `json:"thumbnail_url"`
			} `json:"image"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &response) != nil || (response.Type != deepseek.SearchTextToImage && response.Type != deepseek.SearchImageToImage) {
		return
	}
	remaining := searchPreviewLimit
	for _, item := range response.Results {
		full := deepseek.SearchPreviewURL(item.Image.URL)
		thumb := deepseek.SearchPreviewURL(item.Image.Thumbnail)
		if full == "" {
			full = thumb
		}
		if full == "" {
			continue
		}
		(TestStreamOutput{}).SendEvent(c, providercore.TestEvent{Type: "image", ImageURL: full, ThumbnailURL: thumb})
		remaining--
		if remaining == 0 {
			return
		}
	}
}

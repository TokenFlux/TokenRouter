package deepseek

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// tools_test.go checks DeepSeek standalone Search, Fetch, OCR, TTS, and ASR
// request preparation, billable unit extraction, HTTP error classification,
// endpoint URL construction, and buffered executor delivery semantics. Each
// test isolates upstream transport stubs so boundary and error cases remain
// deterministic without external network IO.

// recordingToolSink captures buffered output emitted by ToolExecutor and
// AlphaSearchExecutor during unit tests.
type recordingToolSink struct {
	head   upstream.OutputHead // recorded HTTP status and headers
	chunks [][]byte            // emitted payload slices in order
	begun  bool                // true once Begin has been called
}

// Begin records the response head written to the test sink.
func (s *recordingToolSink) Begin(head upstream.OutputHead) error {
	s.head = head
	s.begun = true
	return nil
}

// Emit appends one semantic output event payload to the test sink.
func (s *recordingToolSink) Emit(event upstream.OutputEvent) error {
	s.chunks = append(s.chunks, append([]byte(nil), event.Data...))
	return nil
}

// Flush satisfies upstream.OutputSink as a no-op for buffered tool responses.
func (s *recordingToolSink) Flush() {}

// buildMultipartToolFixture constructs a multipart/form-data body and matching
// Content-Type header for OCR and ASR validation tests.
func buildMultipartToolFixture(t *testing.T, fields map[string]string, fileField string, fileName string, fileBytes []byte) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, val := range fields {
		require.NoError(t, writer.WriteField(key, val))
	}
	if fileField != "" {
		part, err := writer.CreateFormFile(fileField, fileName)
		require.NoError(t, err)
		_, err = part.Write(fileBytes)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return writer.FormDataContentType(), buf.Bytes()
}

// TestPrepareToolRequestJSON supplies valid and malformed JSON payloads for
// standalone Search, Fetch, and TTS endpoints. It verifies required query, url,
// and text extraction alongside rejection of blank fields and invalid JSON.
func TestPrepareToolRequestJSON(t *testing.T) {
	prepared, err := PrepareToolRequest(ToolSearch, "application/json", []byte(`{"query":"deepseek search api","count":5}`))
	require.NoError(t, err)
	require.Equal(t, "deepseek search api", prepared.ModerationText)

	prepared, err = PrepareToolRequest(ToolFetch, "application/json", []byte(`{"url":"https://api-docs.deepseek.com/"}`))
	require.NoError(t, err)
	require.Equal(t, "https://api-docs.deepseek.com/", prepared.ModerationText)

	prepared, err = PrepareToolRequest(ToolTTS, "application/json", []byte(`{"text":"你好世界","voice_id":"stella"}`))
	require.NoError(t, err)
	require.Equal(t, "你好世界", prepared.ModerationText)

	_, err = PrepareToolRequest(ToolSearch, "application/json", []byte(`{"query":"   "}`))
	require.ErrorContains(t, err, "query is required")

	_, err = PrepareToolRequest(ToolFetch, "application/json", []byte(`{"query":"wrong field"}`))
	require.ErrorContains(t, err, "url is required")

	_, err = PrepareToolRequest(ToolTTS, "application/json", []byte(`{"text":"   "}`))
	require.ErrorContains(t, err, "text is required")

	_, err = PrepareToolRequest(ToolSearch, "application/json", []byte(`not-json`))
	require.Error(t, err)
}

// TestPrepareToolRequestMultipartAndTTS supplies multipart OCR and ASR uploads
// and UTF-8 TTS requests to PrepareToolRequest. It verifies required file and
// purpose checks, Accept header selection, and Unicode rune counting.
func TestPrepareToolRequestMultipartAndTTS(t *testing.T) {
	preparedTTS, err := PrepareToolRequest(ToolTTS, "application/json", []byte(`{"text":"你好，世界!","voice_id":"stella"}`))
	require.NoError(t, err)
	require.Equal(t, 6, preparedTTS.RequestedTTSChars)
	require.Equal(t, "*/*", preparedTTS.Accept)
	require.Equal(t, "你好，世界!", preparedTTS.ModerationText)

	ocrCT, ocrBody := buildMultipartToolFixture(t, map[string]string{"purpose": "rich_layout_recognition"}, "file", "doc.png", []byte("png-bytes"))
	preparedOCR, err := PrepareToolRequest(ToolOCR, ocrCT, ocrBody)
	require.NoError(t, err)
	require.Equal(t, ocrCT, preparedOCR.ContentType)
	require.Empty(t, preparedOCR.ModerationText)
	require.Equal(t, ocrBody, preparedOCR.Body)

	_, err = PrepareToolRequest(ToolOCR, "application/json", []byte(`{"file":"x"}`))
	require.ErrorContains(t, err, "multipart/form-data with boundary is required")

	emptyFileCT, emptyFileBody := buildMultipartToolFixture(t, nil, "file", "empty.png", nil)
	_, err = PrepareToolRequest(ToolASR, emptyFileCT, emptyFileBody)
	require.ErrorContains(t, err, "file is required")

	blankPurposeCT, blankPurposeBody := buildMultipartToolFixture(t, map[string]string{"purpose": "   "}, "file", "doc.png", []byte("png"))
	_, err = PrepareToolRequest(ToolOCR, blankPurposeCT, blankPurposeBody)
	require.ErrorContains(t, err, "purpose must not be empty")
}

// TestCountToolBillableOperations evaluates populated and empty Search and
// Fetch JSON payloads against DeepSeek's billability rules. Empty Search result
// arrays and blank Fetch content strings must record zero billable calls.
func TestCountToolBillableOperations(t *testing.T) {
	searchCalls, fetchCalls := CountToolBillableOperations(ToolSearch, []byte(`{"results":[{"title":"Docs","url":"https://api-docs.deepseek.com"}]}`))
	require.Equal(t, 1, searchCalls)
	require.Equal(t, 0, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolSearch, []byte(`{"results":[]}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 0, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolFetch, []byte(`{"title":"Docs","content":"# Hello"}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 1, fetchCalls)

	searchCalls, fetchCalls = CountToolBillableOperations(ToolFetch, []byte(`{"title":"Empty","content":"   "}`))
	require.Equal(t, 0, searchCalls)
	require.Equal(t, 0, fetchCalls)
}

// TestClassifyToolHTTPError exercises non-2xx DeepSeek tool status codes across
// client, media, billing, rate-limit, and server errors. Terminal 400/403/404/413/415/422
// responses skip failover and health penalties, while 429 skips model cooldowns.
func TestClassifyToolHTTPError(t *testing.T) {
	for _, status := range []int{
		http.StatusBadRequest,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity,
	} {
		decision := ClassifyToolHTTPError(status)
		require.False(t, decision.Failover)
		require.False(t, decision.RecordHealth)
		require.False(t, decision.BalanceCooldown)
	}

	// Non-Fetch tools fail over on 404 (without model cooldown) and 403 (with health).
	ocrNotFound := ClassifyToolHTTPErrorForKind(ToolOCR, http.StatusNotFound)
	require.True(t, ocrNotFound.Failover)
	require.True(t, ocrNotFound.SkipModelCooldown)
	require.False(t, ocrNotFound.RecordHealth)

	ocrForbidden := ClassifyToolHTTPErrorForKind(ToolOCR, http.StatusForbidden)
	require.True(t, ocrForbidden.Failover)
	require.True(t, ocrForbidden.RecordHealth)

	payDecision := ClassifyToolHTTPError(http.StatusPaymentRequired)
	require.True(t, payDecision.Failover)
	require.True(t, payDecision.BalanceCooldown)
	require.True(t, payDecision.RecordHealth)

	rateDecision := ClassifyToolHTTPError(http.StatusTooManyRequests)
	require.True(t, rateDecision.Failover)
	require.True(t, rateDecision.SkipModelCooldown)
	require.False(t, rateDecision.RecordHealth)

	authDecision := ClassifyToolHTTPError(http.StatusUnauthorized)
	require.True(t, authDecision.Failover)
	require.True(t, authDecision.RecordHealth)

	serverDecision := ClassifyToolHTTPError(http.StatusServiceUnavailable)
	require.True(t, serverDecision.Failover)
	require.True(t, serverDecision.RecordHealth)
}

// TestToolEndpointURL resolves standalone Search, Fetch, OCR, TTS, and ASR URLs
// from bare DeepSeek roots and versioned relay bases. Each ToolKind also maps
// to its canonical gateway ProtocolID without duplicate /v1 segments.
func TestToolEndpointURL(t *testing.T) {
	require.Equal(t, "https://api.deepseek.com/v1/tools/search", ToolEndpointURL("https://api.deepseek.com", ToolSearch))
	require.Equal(t, "https://api.deepseek.com/v1/tools/fetch", ToolEndpointURL("https://api.deepseek.com/", ToolFetch))
	require.Equal(t, "https://api.deepseek.com/v1/tools/ocr", ToolEndpointURL("https://api.deepseek.com", ToolOCR))
	require.Equal(t, "https://api.deepseek.com/v1/tools/tts", ToolEndpointURL("https://api.deepseek.com", ToolTTS))
	require.Equal(t, "https://api.deepseek.com/v1/tools/asr", ToolEndpointURL("https://api.deepseek.com", ToolASR))
	require.Equal(t, "https://relay.example.com/v1/tools/ocr", ToolEndpointURL("https://relay.example.com/v1", ToolOCR))
	require.Equal(t, protocol.ProtocolDeepSeekOCR, ToolOCR.ProtocolID())
	require.Equal(t, protocol.ProtocolDeepSeekTTS, ToolTTS.ProtocolID())
	require.Equal(t, protocol.ProtocolDeepSeekASR, ToolASR.ProtocolID())
}

// TestToolExecutorExecute runs buffered Search, OCR, TTS, and ASR exchanges
// against stubbed HTTP transports. Successful HTTP 200 responses extract billed
// calls, pages, runes, and hours while non-2xx responses return HTTPError with
// zero billed units and no committed client output.
func TestToolExecutorExecute(t *testing.T) {
	t.Run("serves billable search response", func(t *testing.T) {
		sink := &recordingToolSink{}
		var capturedAuth string
		target := &ToolTarget{
			ProviderID: 7,
			URL:        "https://api.deepseek.com/v1/tools/search",
			Token:      "sk-test",
			Do: func(req *http.Request) (*http.Response, error) {
				capturedAuth = req.Header.Get("Authorization")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-123"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"results":[{"title":"Result"}]}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolSearch, target, []byte(`{"query":"hello"}`), sink)
		require.NoError(t, err)
		require.Equal(t, "Bearer sk-test", capturedAuth)
		require.True(t, result.Served)
		require.Equal(t, 1, result.SearchCount)
		require.Equal(t, 0, result.FetchCount)
		require.Equal(t, ToolModelSearch, result.Model)
		require.Equal(t, "req-123", result.RequestID)
		require.True(t, sink.begun)
		require.Equal(t, http.StatusOK, sink.head.Status)
		require.Len(t, sink.chunks, 1)
	})

	t.Run("extracts OCR page_count while ignoring informational token usage", func(t *testing.T) {
		ocrCT, ocrBody := buildMultipartToolFixture(t, map[string]string{"purpose": "rich_layout_recognition"}, "file", "page.png", []byte("img"))
		var gotCT string
		target := &ToolTarget{
			ProviderID:  8,
			URL:         "https://api.deepseek.com/v1/tools/ocr",
			Token:       "sk-ocr",
			ContentType: ocrCT,
			Do: func(req *http.Request) (*http.Response, error) {
				gotCT = req.Header.Get("Content-Type")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"id":"ocr-1","page_count":3,"usage":{"input_tokens":128,"output_tokens":23,"total_tokens":151}}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolOCR, target, ocrBody, nil)
		require.NoError(t, err)
		require.Equal(t, ocrCT, gotCT)
		require.True(t, result.Served)
		require.Equal(t, 3, result.OCRPages)
		require.Zero(t, result.Usage.InputTokens)
		require.Zero(t, result.Usage.OutputTokens)
	})

	t.Run("bills TTS rune count only when HTTP 200 returns non-empty audio", func(t *testing.T) {
		sink := &recordingToolSink{}
		target := &ToolTarget{
			ProviderID:        9,
			URL:               "https://api.deepseek.com/v1/tools/tts",
			Token:             "sk-tts",
			RequestedTTSChars: 4,
			Do: func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "*/*", req.Header.Get("Accept"))
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(bytes.NewBufferString("RIFF....WAVE")),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolTTS, target, []byte(`{"text":"你好世界","voice_id":"stella"}`), sink)
		require.NoError(t, err)
		require.True(t, result.Served)
		require.Equal(t, 4, result.TTSChars)
		require.Equal(t, "audio/wav", sink.head.Header.Get("Content-Type"))
	})

	t.Run("converts ASR duration_ms into billed audio hours", func(t *testing.T) {
		asrCT, asrBody := buildMultipartToolFixture(t, nil, "file", "clip.wav", []byte("RIFF"))
		target := &ToolTarget{
			ProviderID:  10,
			URL:         "https://api.deepseek.com/v1/tools/asr",
			Token:       "sk-asr",
			ContentType: asrCT,
			Do: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"request_id":"asr-1","text":"你好，世界。","duration_ms":1800000}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolASR, target, asrBody, nil)
		require.NoError(t, err)
		require.True(t, result.Served)
		require.InDelta(t, 0.5, result.ASRHours, 1e-12)
	})

	t.Run("returns HTTPError without writing sink or billing on upstream error", func(t *testing.T) {
		sink := &recordingToolSink{}
		target := &ToolTarget{
			ProviderID:        7,
			URL:               "https://api.deepseek.com/v1/tools/tts",
			Token:             "sk-test",
			RequestedTTSChars: 10,
			Do: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"invalid voice_id"}}`)),
				}, nil
			},
		}
		result, err := (ToolExecutor{}).Execute(context.Background(), ToolTTS, target, []byte(`{"text":"hello world"}`), sink)
		require.Error(t, err)
		require.False(t, result.Served)
		require.Zero(t, result.TTSChars)
		require.False(t, sink.begun)
		var httpErr *HTTPError
		require.ErrorAs(t, err, &httpErr)
		require.Equal(t, http.StatusBadRequest, httpErr.Status)
	})

	t.Run("rejects HTTP 200 JSON error on TTS and overflow page_count on OCR without billing", func(t *testing.T) {
		sink := &recordingToolSink{}
		ttsTarget := &ToolTarget{
			ProviderID:        11,
			URL:               "https://api.deepseek.com/v1/tools/tts",
			Token:             "sk-tts",
			RequestedTTSChars: 12,
			Do: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"invalid key"}}`)),
				}, nil
			},
		}
		res, err := (ToolExecutor{}).Execute(context.Background(), ToolTTS, ttsTarget, []byte(`{"text":"hello world!"}`), sink)
		require.Error(t, err)
		require.False(t, res.Served)
		require.Zero(t, res.TTSChars)
		require.False(t, sink.begun)

		ocrCT, ocrBody := buildMultipartToolFixture(t, nil, "file", "doc.png", []byte("png"))
		ocrTarget := &ToolTarget{
			ProviderID:  12,
			URL:         "https://api.deepseek.com/v1/tools/ocr",
			Token:       "sk-ocr",
			ContentType: ocrCT,
			Do: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"page_count":1e20}`)),
				}, nil
			},
		}
		ocrRes, ocrErr := (ToolExecutor{}).Execute(context.Background(), ToolOCR, ocrTarget, ocrBody, nil)
		require.Error(t, ocrErr)
		require.False(t, ocrRes.Served)
		require.Zero(t, ocrRes.OCRPages)
	})
}

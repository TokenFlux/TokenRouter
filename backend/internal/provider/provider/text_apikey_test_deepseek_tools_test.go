package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// text_apikey_test_deepseek_tools_test.go verifies standalone DeepSeek tool
// connection probes and adaptive protocol selection on DeepSeek API-key
// providers. Tests exercise built-in PNG and WAV sample synthesis, optional
// base64 uploads, TTS audio events, 401 error persistence, and tool-only
// fallback when no text protocols are enabled.

// deepSeekTestStoreStub records SetError calls from provider test runs without
// touching PostgreSQL storage.
type deepSeekTestStoreStub struct {
	recordedID  int64  // provider ID passed to SetError
	recordedMsg string // error text passed to SetError
}

// deepSeekTestLoaderStub binds one in-memory provider record to NativeProtocolTest
// so TestService exercises full protocol eligibility and route selection.
type deepSeekTestLoaderStub struct {
	native *NativeProtocolTest  // shared DeepSeek test executor
	record *providercore.Record // active provider fixture under test
}

// SetError captures the provider ID and message reported by a 401 test probe.
func (s *deepSeekTestStoreStub) SetError(_ context.Context, id int64, msg string) error {
	s.recordedID = id
	s.recordedMsg = msg
	return nil
}

// LoadTestTarget returns the NativeProtocolTest target for the active fixture.
func (l deepSeekTestLoaderStub) LoadTestTarget(context.Context, providercore.TestRequest) (providercore.TestTarget, error) {
	return l.native.Target(l.record), nil
}

// TestNativeProtocolTestDeepSeekToolsSingleSelect exercises explicit protocol
// selection for Search, Fetch, OCR, TTS, and ASR through TestService.Test. It
// verifies built-in PNG/WAV generation, custom file overrides, and TTS audio
// playback event emission without requiring a model ID.
func TestNativeProtocolTestDeepSeekToolsSingleSelect(t *testing.T) {
	var seenPaths []string
	var seenPurposes []string
	var seenFileNames []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		switch r.URL.Path {
		case "/v1/tools/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[{"title":"DeepSeek API"}]}`)
		case "/v1/tools/fetch":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"url":"https://api-docs.deepseek.com/","content":"# Docs"}`)
		case "/v1/tools/ocr":
			mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			require.NoError(t, err)
			require.Equal(t, "multipart/form-data", mediaType)
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, partErr := mr.NextPart()
				if partErr == io.EOF {
					break
				}
				require.NoError(t, partErr)
				data, readErr := io.ReadAll(part)
				require.NoError(t, readErr)
				if part.FormName() == "purpose" {
					seenPurposes = append(seenPurposes, string(data))
				}
				if part.FormName() == "file" {
					seenFileNames = append(seenFileNames, part.FileName())
					_, decodeErr := png.Decode(bytes.NewReader(data))
					require.NoError(t, decodeErr)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"page_count":1,"markdown":"OK"}`)
		case "/v1/tools/tts":
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write([]byte("RIFF\x24\x00\x00\x00WAVEfmt "))
		case "/v1/tools/asr":
			mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			require.NoError(t, err)
			require.Equal(t, "multipart/form-data", mediaType)
			mr := multipart.NewReader(r.Body, params["boundary"])
			part, partErr := mr.NextPart()
			require.NoError(t, partErr)
			require.Equal(t, "file", part.FormName())
			seenFileNames = append(seenFileNames, part.FileName())
			wavBytes, readErr := io.ReadAll(part)
			require.NoError(t, readErr)
			require.True(t, bytes.HasPrefix(wavBytes, []byte("RIFF")))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"text":"hello","duration_ms":500}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	native := &NativeProtocolTest{
		Transport:   systemUsageHTTP{server.Client()},
		ValidateURL: func(raw string) (string, error) { return raw, nil },
	}
	record := &providercore.Record{
		ID:       42,
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Status:   providercore.StatusActive,
		Credentials: map[string]any{
			"api_key":  "sk-deepseek-test",
			"base_url": server.URL + "/v1",
			"upstream_protocols": []any{
				"openai_chat_completions",
				"deepseek_search",
				"deepseek_fetch",
				"deepseek_ocr",
				"deepseek_tts",
				"deepseek_asr",
			},
		},
	}
	svc := providercore.NewTestService(deepSeekTestLoaderStub{native: native, record: record}, providercore.TestOptions{Now: time.Now})

	customPNG, err := defaultDeepSeekTestPNG()
	require.NoError(t, err)

	for _, tc := range []struct {
		protocol  string                              // selected test_protocol string
		input     *providercore.DeepSeekToolTestInput // optional tool-specific overrides
		wantAudio bool                                // whether an audio event must be emitted
	}{
		{"deepseek_search", nil, false},
		{"deepseek_fetch", nil, false},
		{"deepseek_ocr", nil, false},
		{"deepseek_ocr", &providercore.DeepSeekToolTestInput{
			Purpose:    "text_recognition",
			FileName:   "custom.png",
			FileBase64: "data:image/png;base64," + base64.StdEncoding.EncodeToString(customPNG),
		}, false},
		{"deepseek_tts", &providercore.DeepSeekToolTestInput{VoiceID: "luna"}, true},
		{"deepseek_asr", nil, false},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			sink := &imageProbeSink{}
			err := svc.Test(t.Context(), providercore.TestRequest{
				ProviderID:   42,
				Protocol:     tc.protocol,
				DeepSeekTool: tc.input,
			}, sink)
			require.NoError(t, err)
			hasAudio := false
			hasComplete := false
			for _, ev := range sink.events {
				if ev.Type == "audio" && strings.HasPrefix(ev.AudioURL, "data:audio/wav;base64,") {
					hasAudio = true
				}
				if ev.Type == "test_complete" && ev.Success {
					hasComplete = true
				}
			}
			require.Equal(t, tc.wantAudio, hasAudio)
			require.True(t, hasComplete)
		})
	}

	require.Equal(t, []string{
		"/v1/tools/search",
		"/v1/tools/fetch",
		"/v1/tools/ocr",
		"/v1/tools/ocr",
		"/v1/tools/tts",
		"/v1/tools/asr",
	}, seenPaths)
	require.Equal(t, []string{"rich_layout_recognition", "text_recognition"}, seenPurposes)
	require.Equal(t, []string{"sample-ocr.png", "custom.png", "sample-asr.wav"}, seenFileNames)
}

// TestNativeProtocolTestAdaptiveSkipsToolsWhenTextEnabledAndProbesToolOnly
// exercises mixed text-and-tool DeepSeek providers alongside tool-only records.
// All-protocol probes must test only text endpoints when present, fall back to
// the first tool on tool-only providers, and persist 401 authentication errors.
func TestNativeProtocolTestAdaptiveSkipsToolsWhenTextEnabledAndProbesToolOnly(t *testing.T) {
	var hitPaths []string
	unauthorized := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPaths = append(hitPaths, r.URL.Path)
		if unauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"bad key"}}`)
			return
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case "/v1/tools/ocr":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"page_count":1,"markdown":"OK"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	store := &deepSeekTestStoreStub{}
	native := &NativeProtocolTest{
		Store:       store,
		Transport:   systemUsageHTTP{server.Client()},
		ValidateURL: func(raw string) (string, error) { return raw, nil },
	}

	// Mixed text + tool provider: "All enabled protocols" probes Chat only and skips OCR.
	mixedRecord := &providercore.Record{
		ID:       51,
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Status:   providercore.StatusActive,
		Credentials: map[string]any{
			"api_key":            "sk-mixed",
			"base_url":           server.URL + "/v1",
			"upstream_protocols": []any{string(protocol.ProtocolOpenAIChatCompletions), string(protocol.ProtocolDeepSeekOCR)},
		},
	}
	mixedSvc := providercore.NewTestService(deepSeekTestLoaderStub{native: native, record: mixedRecord}, providercore.TestOptions{Now: time.Now})
	mixedSink := &imageProbeSink{}
	require.NoError(t, mixedSvc.Test(t.Context(), providercore.TestRequest{
		ProviderID: 51,
		Model:      "deepseek-chat",
	}, mixedSink))
	require.Equal(t, []string{"/v1/chat/completions"}, hitPaths)

	// Tool-only provider: scheduled background test falls back to first enabled tool (OCR) with empty Model.
	hitPaths = nil
	toolOnlyRecord := &providercore.Record{
		ID:       52,
		Platform: capability.PlatformDeepseek,
		Type:     capability.ProviderTypeAPIKey,
		Status:   providercore.StatusActive,
		Credentials: map[string]any{
			"api_key":            "sk-tool-only",
			"base_url":           server.URL + "/v1",
			"upstream_protocols": []any{string(protocol.ProtocolDeepSeekOCR), string(protocol.ProtocolDeepSeekTTS)},
		},
	}
	toolSvc := providercore.NewTestService(deepSeekTestLoaderStub{native: native, record: toolOnlyRecord}, providercore.TestOptions{Now: time.Now})
	bgRes, bgErr := toolSvc.RunTestBackground(t.Context(), 52, "")
	require.NoError(t, bgErr)
	require.Equal(t, "success", bgRes.Status)
	require.Equal(t, []string{"/v1/tools/ocr"}, hitPaths)

	// 401 on tool-only probe must fail the test and persist SetError on the provider.
	unauthorized = true
	failSink := &imageProbeSink{}
	err := toolSvc.Test(t.Context(), providercore.TestRequest{
		ProviderID: 52,
		Protocol:   "deepseek_ocr",
	}, failSink)
	require.Error(t, err)
	require.Equal(t, int64(52), store.recordedID)
	require.Contains(t, store.recordedMsg, "401")

	// Explicit 0-byte upload carrying a filename must fail instead of falling back to built-in PNG.
	unauthorized = false
	emptyUploadSink := &imageProbeSink{}
	err = toolSvc.Test(t.Context(), providercore.TestRequest{
		ProviderID: 52,
		Protocol:   "deepseek_ocr",
		DeepSeekTool: &providercore.DeepSeekToolTestInput{
			FileName:   "empty.png",
			FileBase64: "",
		},
	}, emptyUploadSink)
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty")

	// Group-routed probe execution targeting deepseek_ocr must succeed even when
	// Attributes returns an error for LLM models.
	nativeWithStrictAttrs := &NativeProtocolTest{
		Store:       store,
		Transport:   systemUsageHTTP{server.Client()},
		ValidateURL: func(raw string) (string, error) { return raw, nil },
		Attributes: func(_ context.Context, _ *providercore.Record, _ int64, _ string, _ string) (modelrules.Resolution, error) {
			return modelrules.Resolution{}, errors.New("unexpected LLM attribute lookup")
		},
	}
	routeSink := &imageProbeSink{}
	routedCtx := providercore.WithTestProtocolRoute(t.Context(), providercore.TestProtocolRoute{
		ClientProtocol:   protocol.ProtocolDeepSeekOCR,
		UpstreamProtocol: protocol.ProtocolDeepSeekOCR,
	})
	routedRun := NewTestRun(routedCtx, nil, routeSink)
	defer routedRun.Cancel()
	require.NoError(t, nativeWithStrictAttrs.ExecuteAdaptive(routedRun, toolOnlyRecord, "", "", protocol.ProtocolDeepSeekOCR))
}

func TestBuildDeepSeekSearchProbe(t *testing.T) {
	sample, err := defaultDeepSeekTestPNG()
	require.NoError(t, err)
	encoded := base64.StdEncoding.EncodeToString(sample)
	left := 0.25
	for _, tc := range []struct {
		name, query string
		custom      *providercore.DeepSeekToolTestInput
		want        string
	}{
		{"legacy", "", nil, `{"query":"DeepSeek","count":3}`},
		{"by text", "  blue ", &providercore.DeepSeekToolTestInput{SearchType: "text_to_image", NeedContent: true}, `{"type":"text_to_image","query":"blue","count":3,"need_content":true}`},
		{"by URL", "", &providercore.DeepSeekToolTestInput{SearchType: "image_to_image", ImageURL: "https://example.org/a", Region: &providercore.DeepSeekSearchRegion{XMin: &left}}, `{"type":"image_to_image","count":3,"image":{"url":"https://example.org/a","region":{"x_min":0.25}}}`},
		{"sample", "", &providercore.DeepSeekToolTestInput{SearchType: "image_to_image"}, `{"type":"image_to_image","count":3,"image":{"base64":"` + encoded + `"}}`},
		{"upload", "similar", &providercore.DeepSeekToolTestInput{SearchType: "image_to_image", FileBase64: encoded}, `{"type":"image_to_image","count":3,"query":"similar","image":{"base64":"` + encoded + `"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildDeepSeekToolTestRequest(deepseek.ToolSearch, tc.query, tc.custom)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(got.Body))
		})
	}
	for _, invalid := range []*providercore.DeepSeekToolTestInput{
		{SearchType: "image_to_image", FileBase64: encoded, ImageURL: "https://example.org/a"},
		{SearchType: "text_to_image", FileBase64: encoded},
		{SearchType: "image_to_image", ImageURL: "ftp://example.org/a"},
		{SearchType: "image_to_image", FileBase64: "aGVsbG8="},
		{SearchType: "image_to_image", Region: &providercore.DeepSeekSearchRegion{XMin: &left, XMax: &left}},
	} {
		_, err := buildDeepSeekSearchProbe("probe", invalid)
		require.Error(t, err)
	}
}

func TestEmitSearchPreviews(t *testing.T) {
	sink := &imageProbeSink{}
	run := NewTestRun(t.Context(), nil, sink)
	defer run.Cancel()
	emitSearchPreviews(run, []byte(`{"type":"text_to_image","results":[
		{"image":{"url":"https://example.org/a?s=%2B","thumbnail_url":"https://example.org/thumb"}},
		{"image":{"url":null,"thumbnail_url":"https://example.org/b"}},
		{"image":{"originurl":"https://example.org/original","url":null,"thumbnail_url":null}},
		{"image":{"url":"javascript:alert(1)","thumbnail_url":"https://a:b@example.org/image"}}
	]}`))
	require.Equal(t, []providercore.TestEvent{
		{Type: "image", ImageURL: "https://example.org/a?s=%2B", ThumbnailURL: "https://example.org/thumb"},
		{Type: "image", ImageURL: "https://example.org/b", ThumbnailURL: "https://example.org/b"},
	}, sink.events)
}

func TestSearchPreviewLimitCountsUsableImages(t *testing.T) {
	sink := &imageProbeSink{}
	run := NewTestRun(t.Context(), nil, sink)
	defer run.Cancel()
	emitSearchPreviews(run, []byte(`{"type":"image_to_image","results":[
		{"image":{"url":null}},
		{"image":{"url":"https://example.org/1"}},
		{"image":{"url":"http://example.org/not-secure"}},
		{"image":{"thumbnail_url":"https://example.org/2"}},
		{"image":{"url":"https://example.org/3"}},
		{"image":{"url":"https://example.org/4"}},
		{"image":{"url":"https://example.org/5"}}
	]}`))
	require.Len(t, sink.events, 3)
	require.Equal(t, "https://example.org/1", sink.events[0].ImageURL)
	require.Equal(t, "https://example.org/2", sink.events[1].ImageURL)
	require.Equal(t, "https://example.org/3", sink.events[2].ImageURL)
}

func TestSearchPreviewPreservesLongSignedLinks(t *testing.T) {
	sink := &imageProbeSink{}
	run := NewTestRun(t.Context(), nil, sink)
	defer run.Cancel()
	link := "https://example.org/image?signature=%2F%2B" + strings.Repeat("a", 8192)
	thumb := link + "&thumb=true"
	emitSearchPreviews(run, []byte(`{"type":"text_to_image","results":[{"image":{"url":"`+link+`","thumbnail_url":"`+thumb+`"}}]}`))
	require.Len(t, sink.events, 1)
	require.Equal(t, link, sink.events[0].ImageURL)
	require.Equal(t, thumb, sink.events[0].ThumbnailURL)
}

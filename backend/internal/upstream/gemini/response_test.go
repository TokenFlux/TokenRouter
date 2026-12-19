package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// nativeStreamTestSink retains native frames for SDK wire-format assertions.
type nativeStreamTestSink struct {
	bytes.Buffer // delivered response bytes
}

// Begin accepts metadata without changing the fixture's captured response bytes.
func (s *nativeStreamTestSink) Begin(upstream.OutputHead) error { return nil }

// Emit records synchronous payload delivery for the native stream fixture.
func (s *nativeStreamTestSink) Emit(event upstream.OutputEvent) error {
	_, err := s.Write(event.Data)
	return err
}

// TestNativeSSEValidationAndFraming exercises native and wrapped provider streams.
// Successful responses preserve complete JSON frames, while missing completion and
// explicit provider errors cannot become apparently successful empty responses.
func TestNativeSSEValidationAndFraming(t *testing.T) {
	first := `{"candidates":[{"content":{"parts":[{"text":"first"}]}}]}`
	last := `{"candidates":[{"content":{"parts":[{"text":"last"}]},"finishReason":"STOP"}]}`
	for _, tc := range []struct {
		name  string // selected failure scenario
		body  string // upstream SSE bytes
		oauth bool   // wrapped response mode
		fails bool   // expected failure result
	}{
		{"rest", "data: " + first + "\n\ndata: " + last + "\n\n", false, false},
		{"oauth", "data: {\"response\":" + first + "}\n\ndata: {\"response\":" + last + "}\n\n", true, false},
		{"done", "data: " + first + "\n\ndata: [DONE]\n\n", false, false},
		{"empty", "", false, true},
		{"missing completion", "data: " + first + "\n\n", false, true},
		{"provider error", "data: {\"error\":{\"code\":429,\"status\":\"RESOURCE_EXHAUSTED\",\"message\":\"fixture quota\"}}\n\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &nativeStreamTestSink{}
			adapter := ResponseAdapter{Options: ResponseOptions{ObserveImages: func([]byte) {}}}
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			_, err := adapter.HandleNativeStreamingResponse(upstream.NewOutputContext(sink), response, time.Now(), tc.oauth)
			if tc.fails {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotContains(t, sink.String(), "[DONE]")
			require.NotContains(t, sink.String(), "\n\n\n")
			for frame := range strings.SplitSeq(strings.TrimSuffix(sink.String(), "\n\n"), "\n\n") {
				require.True(t, strings.HasPrefix(frame, "data: "), frame)
				require.True(t, json.Valid([]byte(strings.TrimPrefix(frame, "data: "))), frame)
			}
		})
	}
}

// TestUnwrapGeminiResponse supplies wrapped, direct, scalar, null, malformed,
// nested, and large response bodies. It checks one-layer object extraction and
// unchanged raw spelling when no object wrapper is selected.
func TestUnwrapGeminiResponse(t *testing.T) {
	// Exercise a response object larger than 50 KiB.
	largePadding := strings.Repeat("x", 50*1024)
	largeInput := []byte(fmt.Sprintf(`{"response":{"id":"big","pad":"%s"}}`, largePadding))
	largeExpected := fmt.Sprintf(`{"id":"big","pad":"%s"}`, largePadding)

	tests := []struct {
		name     string // case identity label
		input    []byte // source response body bytes
		expected string // expected unwrapped JSON text
		wantErr  bool   // expected unwrap error presence
	}{
		{
			name: "正常 response 包装（JSON 对象）",

			input: []byte(`{"response":{"key":"val"}}`),

			expected: `{"key":"val"}`,
		},

		{
			name:     "无包装直接返回",
			input:    []byte(`{"key":"val"}`),
			expected: `{"key":"val"}`,
		},

		{
			name:     "空 JSON",
			input:    []byte(`{}`),
			expected: `{}`,
		},

		{
			name:     "null response 返回原始 body",
			input:    []byte(`{"response":null}`),
			expected: `{"response":null}`,
		},

		{
			name:     "非法 JSON 返回原始 body",
			input:    []byte(`not json`),
			expected: `not json`,
		},

		{
			name: "response 为基础类型 string 返回原始 body",

			input: []byte(`{"response":"hello"}`),

			expected: `{"response":"hello"}`,
		},

		{
			name: "嵌套 response 只解一层",

			input: []byte(`{"response":{"response":{"inner":true}}}`),

			expected: `{"response":{"inner":true}}`,
		},

		{
			name:     "大型 JSON >50KB",
			input:    largeInput,
			expected: largeExpected,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UnwrapGeminiResponse(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expected, strings.TrimSpace(string(got)))
		})
	}
}

// TestExtractGeminiUsage supplies ordinary, cached, thinking, absent, null,
// and explicit-zero usage metadata. It checks normalized input/output/cache
// buckets and distinguishes an absent observation from present zero counters.
func TestExtractGeminiUsage(t *testing.T) {
	tests := []struct {
		name      string               // case identity label
		input     string               // source usage JSON text
		wantNil   bool                 // expected absent usage observation
		wantUsage *protocol.TokenUsage // expected normalized token counters
	}{
		{
			name: "完整 usageMetadata",

			input: `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50,"cachedContentTokenCount":20}}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          80,
				OutputTokens:         50,
				CacheReadInputTokens: 20,
			},
		},

		{
			name: "包含 thoughtsTokenCount",

			input: `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"thoughtsTokenCount":50}}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          100,
				OutputTokens:         70,
				CacheReadInputTokens: 0,
			},
		},

		{
			name: "包含 thoughtsTokenCount 与缓存",

			input: `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"cachedContentTokenCount":30,"thoughtsTokenCount":50}}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          70,
				OutputTokens:         70,
				CacheReadInputTokens: 30,
			},
		},

		{
			name: "缺失 cachedContentTokenCount",

			input: `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50}}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          100,
				OutputTokens:         50,
				CacheReadInputTokens: 0,
			},
		},

		{
			name:    "无 usageMetadata",
			input:   `{"candidates":[]}`,
			wantNil: true,
		},

		{
			// gjson treats an explicit null as an existing field, so usage is a zero-valued
			// TokenUsage rather than nil.

			name: "null usageMetadata — gjson Exists 为 true",

			input: `{"usageMetadata":null}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 0,
			},
		},

		{
			name: "零值字段",

			input: `{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"cachedContentTokenCount":0}}`,

			wantNil: false,

			wantUsage: &protocol.TokenUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractGeminiUsage([]byte(tt.input))
			if tt.wantNil {
				if got != nil {
					t.Fatalf("期望返回 nil，实际返回 %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("期望返回非 nil，实际返回 nil")
				return
			}
			if got.InputTokens != tt.wantUsage.InputTokens {
				t.Errorf("InputTokens: 期望 %d，实际 %d", tt.wantUsage.InputTokens, got.InputTokens)
			}
			if got.OutputTokens != tt.wantUsage.OutputTokens {
				t.Errorf("OutputTokens: 期望 %d，实际 %d", tt.wantUsage.OutputTokens, got.OutputTokens)
			}
			if got.CacheReadInputTokens != tt.wantUsage.CacheReadInputTokens {
				t.Errorf("CacheReadInputTokens: 期望 %d，实际 %d", tt.wantUsage.CacheReadInputTokens, got.CacheReadInputTokens)
			}
		})
	}
}

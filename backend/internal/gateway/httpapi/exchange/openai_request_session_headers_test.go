package exchange

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// openai_request_session_headers_test.go verifies Codex routing hint encoding,
// stale hint removal on API-key attempts, and body-field memoization across
// paired HTTP routing callbacks. Synthetic buffers and multi-megabyte fixtures
// protect detached string ownership, zero-allocation API-key hint cleanup, and
// near-zero allocations when skipping escaped scalar input strings.

// TestOpenAIHTTPRoutingHeadersAndDiagnostics_SingleScanStaleCleanupAndDetachment
// exercises OAuth and API-key routing callbacks with escaped keys, duplicate
// keys, fast-tier normalization, stale noncanonical header removal, and escaped
// multi-megabyte scalar input bodies. Retained values must stay detached from
// caller slices, and skipping an 8 MiB escaped input string without service_tier
// must not allocate an unescaped input buffer.
func TestOpenAIHTTPRoutingHeadersAndDiagnostics_SingleScanStaleCleanupAndDetachment(t *testing.T) {
	oauthProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			ID:           101,
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeOAuth,
		},
	}
	apiKeyProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			ID:           102,
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	t.Run("oauth paired callbacks share scan, normalize fast tier, and detach strings", func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		ctx := logging.IntoContext(context.Background(), zap.New(core))
		headers := http.Header{"X-Codex-Routing-Hint": {"model=stale"}}
		mutableBody := []byte(`{"\u006dodel":"gpt-5.6-sol","\u006dodel":"gpt-5.6-ignored","service\u005ftier":"fast","service_tier":"flex","input":"hello"}`)

		routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, oauthProvider, "http")
		routingHint(headers, mutableBody)
		require.Equal(t, "model=gpt-5.6-sol;tier=priority", headers.Get(openai.CodexRoutingHintHeader))

		diagnostics(headers, mutableBody)
		entries := logs.All()
		require.Len(t, entries, 1)
		ctxMap := entries[0].ContextMap()
		require.Equal(t, "http", ctxMap["transport"])
		require.Equal(t, int64(101), ctxMap["provider_id"])
		require.Equal(t, "gpt-5.6-sol", ctxMap["final_model"])
		require.Equal(t, "priority", ctxMap["final_service_tier"])
		require.Equal(t, true, ctxMap["routing_hint_generated"])

		// Overwrite mutableBody in place in this synthetic test to verify that
		// retained header and log strings were cloned away from body's backing bytes.
		for i := range mutableBody {
			mutableBody[i] = 'x'
		}
		require.Equal(t, "model=gpt-5.6-sol;tier=priority", headers.Get(openai.CodexRoutingHintHeader))
		require.Equal(t, "gpt-5.6-sol", entries[0].ContextMap()["final_model"])

		// Supplying a distinct replacement slice refreshes the memoized fields.
		rewrittenBody := []byte("\xef\xbb\xbf" + `{"model":"gpt-5.6-mini","service_tier":"ultrafast"}`)
		routingHint(headers, rewrittenBody)
		diagnostics(headers, rewrittenBody)
		require.Equal(t, "model=gpt-5.6-mini;tier=ultrafast", headers.Get(openai.CodexRoutingHintHeader))
		require.Len(t, logs.All(), 2)
		require.Equal(t, "gpt-5.6-mini", logs.All()[1].ContextMap()["final_model"])
		require.Equal(t, "ultrafast", logs.All()[1].ContextMap()["final_service_tier"])
	})

	t.Run("api key strips stale hints with zero body scan allocations and logs final body", func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		ctx := logging.IntoContext(context.Background(), zap.New(core))
		largeBody := []byte(`{"model":"gpt-5.6-api","service_tier":"priority","input":"` + strings.Repeat("p", 2<<20) + `"}`)
		snapshot := bytes.Clone(largeBody)

		headers := http.Header{
			"x-codex-routing-hint": {"model=old-lower"},
			"X-CODEX-ROUTING-HINT": {"model=old-upper"},
		}
		routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, apiKeyProvider, "http_passthrough")
		staleVals := []string{"model=stale"}
		allocs := testing.AllocsPerRun(10, func() {
			headers["x-codex-routing-hint"] = staleVals
			routingHint(headers, largeBody)
		})
		require.Equal(t, 0.0, allocs)
		require.Empty(t, headers.Values(openai.CodexRoutingHintHeader))

		headers[" X-Codex-Routing-Hint "] = []string{"model=stale-spaced"}

		routingHint(headers, largeBody)
		require.Empty(t, headers)

		diagnostics(headers, largeBody)
		entries := logs.All()
		require.Len(t, entries, 1)
		ctxMap := entries[0].ContextMap()
		require.Equal(t, "http_passthrough", ctxMap["transport"])
		require.Equal(t, int64(102), ctxMap["provider_id"])
		require.Equal(t, "gpt-5.6-api", ctxMap["final_model"])
		require.Equal(t, "priority", ctxMap["final_service_tier"])
		require.Equal(t, false, ctxMap["routing_hint_generated"])
		require.Equal(t, snapshot, largeBody)
	})

	t.Run("escaped 8 MiB scalar input without service_tier skips unescape buffer allocation", func(t *testing.T) {
		escapedChunk := `line1\nline2\t\"quoted\"\\tail\n`
		escapedInput := strings.Repeat(escapedChunk, (8<<20)/len(escapedChunk))
		escapedBody := []byte(`{"model":"gpt-5","input":"` + escapedInput + `"}`)

		res := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				model, tier := readOpenAIRoutingBodyFields(escapedBody)
				if model != "gpt-5" || tier != "" {
					b.Fatalf("unexpected routing fields: model=%q tier=%q", model, tier)
				}
			}
		})
		require.LessOrEqual(t, res.AllocedBytesPerOp(), int64(256))
	})
}

// BenchmarkOpenAIHTTPRoutingHeadersAndDiagnostics8MB measures paired
// RoutingHint and Diagnostics execution on 8 MiB Responses bodies omitting
// service_tier, covering both multi-message arrays and escaped scalar input
// strings across OAuth hint encoding and API-key stale-hint cleanup paths.
func BenchmarkOpenAIHTTPRoutingHeadersAndDiagnostics8MB(b *testing.B) {
	msg := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("a", 8192) + `"}]}`
	items := make([]string, 1024)
	for i := range items {
		items[i] = msg
	}
	body := []byte(`{"model":"gpt-5.6-sol","stream":false,"instructions":"helpful","input":[` + strings.Join(items, ",") + `]}`)
	escapedChunk := `line1\nline2\t\"quoted\"\\tail\n`
	escapedBody := []byte(`{"model":"gpt-5.6-sol","input":"` + strings.Repeat(escapedChunk, (8<<20)/len(escapedChunk)) + `"}`)
	oauthProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			ID:           101,
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeOAuth,
		},
	}
	apiKeyProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			ID:           102,
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	b.Run("oauth", func(b *testing.B) {
		headers := make(http.Header, 2)
		ctx := context.Background()
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, oauthProvider, "http")
			routingHint(headers, body)
			diagnostics(headers, body)
		}
	})

	b.Run("api_key", func(b *testing.B) {
		headers := make(http.Header, 2)
		ctx := context.Background()
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			headers.Set(openai.CodexRoutingHintHeader, "model=stale")
			routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, apiKeyProvider, "http_passthrough")
			routingHint(headers, body)
			diagnostics(headers, body)
		}
	})

	b.Run("escaped_scalar_input_oauth", func(b *testing.B) {
		headers := make(http.Header, 2)
		ctx := context.Background()
		b.SetBytes(int64(len(escapedBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			routingHint, diagnostics := BindOpenAIHTTPRoutingCallbacks(ctx, oauthProvider, "http")
			routingHint(headers, escapedBody)
			diagnostics(headers, escapedBody)
		}
	})

	b.Run("escaped_scalar_input_fields", func(b *testing.B) {
		b.SetBytes(int64(len(escapedBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			model, tier := readOpenAIRoutingBodyFields(escapedBody)
			if model != "gpt-5.6-sol" || tier != "" {
				b.Fatalf("unexpected routing fields: model=%q tier=%q", model, tier)
			}
		}
	})
}

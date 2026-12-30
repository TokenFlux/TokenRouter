//go:build integration

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpg "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	usagepg "github.com/TokenFlux/TokenRouter/internal/usage/postgres"
)

// gateway_image_settlement_scenario_integration_test.go exercises image_conversion.go,
// grok_media_execution.go, normalize.go and record.go through the gateway.
// With local upstream fixtures, the settlement store and queued log writer
// use the same migrated PostgreSQL database.

type imageSettlementCatalog map[string]*pricing.CatalogModelPricing

func (c imageSettlementCatalog) GetModelPricing(model string) *pricing.CatalogModelPricing {
	return c[model]
}

func (imageSettlementCatalog) ForceUpdate() error { return nil }

// TestGatewayImageSettlement checks the wire request, wallet delta and recorded
// billable units together. A successful HTTP response alone proves none of them.
func TestGatewayImageSettlement(t *testing.T) {
	f := newDatabaseFixture(t)
	ctx := t.Context()
	_, err := f.db.ExecContext(ctx, "INSERT INTO users (id,email,password_hash,balance) VALUES ($1,'image@test.invalid','fixture',1000)", labUserID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, "INSERT INTO groups (id,name) VALUES ($1,'image-lab')", labGroupID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, "INSERT INTO api_keys (id,user_id,group_id,name,key,billing_mode) VALUES ($1,$2,$3,'images','lab-api-key','balance')", labKeyID, labUserID, labGroupID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, "INSERT INTO providers (id,name,platform,type) VALUES (101,'images','openai','apikey'),(102,'google','gemini','apikey'),(103,'xai','grok','apikey'),(104,'backup','grok','apikey'),(105,'hosted','openai','oauth')")
	require.NoError(t, err)
	calendar := timezone.NewCalendar(time.UTC)
	logs := usagepg.NewUsageLogRepository(f.client, f.db, nil, calendar)
	t.Cleanup(logs.StopUsageBatchers)
	funds := billingpg.NewSettlementStore(f.db, calendar, nil)
	const (
		openAI     = "gpt-image-2"
		google     = "gemini-3.1-flash-image"
		grok       = "grok-imagine-image-2.0"
		imagesPath = "/v1/images/generations"
	)
	catalog := imageSettlementCatalog{
		openAI: {InputCostPerToken: 0.000005, OutputCostPerImageToken: 0.00003, ImageOutputPricePresent: true},
		google: {CatalogRules: pricing.CatalogRules{ImagePrices: pricing.MediaPrices{"1K": 0.067, "2K": 0.101, "4K": 0.151}}},
		grok: {CatalogRules: pricing.CatalogRules{InputPricePerImage: new(0.01), ImagePricesByQuality: map[string]pricing.MediaPrices{
			"low":    {"1K": 0.04, "1.5K": 0.05, "2K": 0.06},
			"medium": {"1K": 0.06, "1.5K": 0.07, "2K": 0.08},
		}}},
	}
	const usage = `"usage":{"input_tokens":10,"output_tokens":100,"output_tokens_details":{"image_tokens":100}}`
	png1K := settlementPNG(t, 1024)
	png4K := settlementPNG(t, 4096)
	one := fmt.Sprintf(`{"data":[{"b64_json":"%s","size":"1024x1024"}],%s}`, png1K, usage)
	gemini := fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"%s"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":100}}`, png4K)
	const gen = `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"imageSize":"1K"}}}`
	// The native JSON and SSE replies carry identical usage for one actual image.
	// The SSE pair repeats the same completion to exercise deduplication too.
	event := fmt.Sprintf(`data: {"type":"image_generation.completed","id":"img","b64_json":"%s","size":"1024x1024",%s}`+"\n\n", png1K, usage)
	sse := event + event + "data: [DONE]\n\n"
	hosted := fmt.Sprintf(`data: {"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":"%s","size":"1024x1024"}],%s}}`+"\n\n", png1K, usage)
	// The same file arrives with provisional format and final JPEG metadata.
	var jpg bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 1024, 1024)), nil))
	jpeg64 := base64.StdEncoding.EncodeToString(jpg.Bytes())
	repeated := fmt.Sprintf(`data: {"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_1","result":"%s","output_format":"auto"}}`+"\n\n"+`data: {"type":"response.completed","response":{"output":[{"type":"image_generation_call","id":"ig_1","result":"%s","output_format":"jpeg"}],%s}}`+"\n\n", jpeg64, jpeg64, usage)
	const (
		askTwo    = `{"model":"gpt-image-2","prompt":"draw","n":2}`
		streamTwo = `{"model":"gpt-image-2","prompt":"draw","n":2,"stream":true}`
	)
	imagesProvider := labProvider{ID: 101, Platform: "openai", Model: openAI, Type: "apikey"}
	oauthProvider := labProvider{ID: 105, Platform: "openai", Model: openAI, Type: "oauth"}
	geminiProvider := labProvider{ID: 102, Platform: "gemini", Model: google, Type: "apikey"}
	grokProvider := labProvider{ID: 103, Platform: "grok", Model: grok, Type: "apikey"}
	for _, tc := range []struct {
		name                    string
		provider                labProvider
		path, request, response string
		wireField, wireValue    string
		tier, source            string
		cost                    float64
		failover                bool
		status                  int
		streamError             bool
		disconnect              bool
		perImage                bool
	}{
		{
			name: "gemini_to_images", provider: imagesProvider, path: "/v1beta/models/" + openAI + ":generateContent",
			request: gen, response: one, wireField: "size", wireValue: "1024x1024",
			tier: "1K", source: "output", cost: 0.00305, status: 200,
		},
		{
			name: "images_to_gemini", provider: geminiProvider, path: imagesPath,
			request: `{"model":"gemini-3.1-flash-image","prompt":"draw"}`, response: gemini, wireField: "generationConfig.imageConfig.imageSize",
			tier: "4K", source: "output", cost: 0.151, status: 200,
		},
		{
			name: "images_to_gemini_explicit", provider: geminiProvider, path: imagesPath,
			request: `{"model":"gemini-3.1-flash-image","prompt":"draw","size":"4096x4096"}`, response: gemini,
			wireField: "generationConfig.imageConfig.imageSize", wireValue: "4K",
			tier: "4K", source: "output", cost: 0.151, status: 200,
		},
		{
			name: "grok_adapted", provider: grokProvider, path: imagesPath,
			request: `{"model":"grok-imagine-image-2.0","prompt":"draw","size":"4096x4096"}`, response: one,
			wireField: "resolution", wireValue: "2k", tier: "2K", source: "input", cost: 0.06, status: 200,
		},
		{
			name: "grok_explicit", provider: grokProvider, path: imagesPath,
			request: `{"model":"grok-imagine-image-2.0","prompt":"draw","resolution":"1.5k","size":"2048x2048"}`, response: one,
			wireField: "resolution", wireValue: "1.5k", tier: "1.5K", source: "input", cost: 0.05, status: 200,
		},
		{
			name: "grok_edit", provider: grokProvider, path: "/v1/images/edits",
			request:  fmt.Sprintf(`{"model":"grok-imagine-image-2.0","prompt":"draw","resolution":"1.5k","quality":"auto","images":[{"image_url":"data:image/png;base64,%s"}]}`, labImagePNG),
			response: one, wireField: "resolution", wireValue: "1.5k",
			tier: "1.5K", source: "input", cost: 0.08, status: 200, // medium edit plus one source
		},
		{
			name: "grok_empty_then_success", provider: grokProvider, path: "/v1beta/models/" + grok + ":generateContent",
			request: gen, response: one, wireField: "resolution", wireValue: "1k",
			tier: "1K", source: "input", cost: 0.04, failover: true, status: 200,
		},
		{
			name: "grok_client_delivery", provider: grokProvider, path: "/v1beta/models/" + grok + ":generateContent",
			request: gen, response: fmt.Sprintf(`{"data":[{"b64_json":"%s","size":"1024x1024"}]}`, labImagePNG),
			wireField: "resolution", wireValue: "1k", tier: "1K", source: "input", cost: 0.04, status: 200, disconnect: true,
		},
		{
			name: "partial_grok", provider: grokProvider, path: imagesPath,
			request: `{"model":"grok-imagine-image-2.0","prompt":"draw","resolution":"2k","n":2}`, response: one,
			wireField: "n", wireValue: "2", tier: "2K", source: "input", cost: 0.06, status: 502,
		},
		{
			name: "partial_oauth", provider: oauthProvider, path: imagesPath, request: askTwo, response: hosted,
			wireField: "tools.0.n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 502,
		},
		{
			name: "oauth_refined_format", provider: oauthProvider, path: imagesPath, request: streamTwo, response: repeated,
			wireField: "tools.0.n", wireValue: "2", tier: "1K", source: "output", cost: 0.067, status: 200, streamError: true, perImage: true,
		},
		{
			name: "partial_oauth_sse", provider: oauthProvider, path: imagesPath, request: streamTwo, response: hosted,
			wireField: "tools.0.n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 200, streamError: true,
		},
		{
			name: "partial_json", provider: imagesProvider, path: imagesPath, request: askTwo, response: one,
			wireField: "n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 502,
		},
		{
			name: "partial_json_to_sse", provider: imagesProvider, path: imagesPath, request: streamTwo, response: one,
			wireField: "n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 502,
		},
		{
			name: "partial_sse_to_json", provider: imagesProvider, path: imagesPath, request: askTwo, response: sse,
			wireField: "n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 502,
		},
		{
			name: "partial_sse", provider: imagesProvider, path: imagesPath, request: streamTwo, response: sse,
			wireField: "n", wireValue: "2", tier: "1K", source: "output", cost: 0.00305, status: 200, streamError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prices := catalog
			if tc.perImage {
				prices = imageSettlementCatalog{openAI: {CatalogRules: pricing.CatalogRules{ImagePrices: pricing.MediaPrices{"1K": 0.067}}}}
			}
			recording := gatewaytestkit.NewRecording(logs, funds, nil, false)
			recording.Dependencies.Calculator = billing.NewCalculator(prices, billing.CalculatorOptions{})
			var calls, emptyCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, readErr := io.ReadAll(r.Body)
				if readErr != nil || gjson.GetBytes(body, tc.wireField).String() != tc.wireValue {
					t.Errorf("unexpected upstream %s: %s (%v)", tc.wireField, body, readErr)
				}
				if strings.HasPrefix(tc.response, "data:") {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			p := tc.provider
			p.Priority = 2
			p.BaseURL = server.URL
			if tc.failover {
				p.ID = 104
			}
			providers := []labProvider{p}
			if tc.failover {
				empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					emptyCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"data":[]}`)
				}))
				defer empty.Close()
				primary := p
				primary.ID = tc.provider.ID
				primary.Priority = 1
				primary.BaseURL = empty.URL
				providers = append([]labProvider{primary}, providers...)
			}
			lab := newProtocolLabRouter(t, labOptions{Recording: recording, Providers: providers, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits, protocol.ProtocolGeminiGenerateContent}})
			var before float64
			require.NoError(t, f.db.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", labUserID).Scan(&before))
			id := telemetry.NewRequestID()
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), telemetry.RequestID, id), http.MethodPost, tc.path, strings.NewReader(tc.request))
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			if tc.disconnect {
				client := &disconnectedImageClient{ResponseRecorder: rec}
				lab.ServeHTTP(client, req)
				require.True(t, client.attempted)
			} else {
				lab.ServeHTTP(rec, req)
			}
			require.Equal(t, tc.status, rec.Code, "%.250s", rec.Body.String())
			require.NotContains(t, rec.Body.String(), "[DONE]")
			if tc.streamError {
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"))
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: image_generation.completed"))
				if tc.perImage {
					require.Contains(t, rec.Body.String(), `"output_format":"jpeg"`)
				}
			} else if tc.status == 502 {
				require.Equal(t, "invalid_upstream_response", gjson.Get(rec.Body.String(), "error.code").String())
				require.NotContains(t, rec.Body.String(), "b64_json")
			}
			require.EqualValues(t, 1, calls.Load())
			if tc.failover {
				require.EqualValues(t, 1, emptyCalls.Load())
			}
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				var charged, actual float64
				var count int
				var providerID int64
				var tier, source, breakdown, resolution, conversion string
				err := f.db.QueryRowContext(ctx, `SELECT $1::numeric-u.balance,l.actual_cost,l.image_count,l.provider_id,l.image_size,l.image_size_source,
                l.image_size_breakdown,COALESCE(l.image_pricing->>'resolution',''), COALESCE(l.protocol_conversion::text,'')
                FROM usage_logs l JOIN users u ON u.id=l.user_id
                JOIN usage_billing_dedup d ON d.request_id=l.billing_key AND d.api_key_id=l.api_key_id
                WHERE l.request_id=$2 AND l.api_key_id=$3`, before, id, labKeyID).Scan(&charged, &actual, &count, &providerID, &tier, &source, &breakdown, &resolution, &conversion)
				require.NoError(c, err)
				if tc.provider.Type == "oauth" && tc.path == imagesPath {
					require.Equal(c, "ir_converted", gjson.Get(conversion, "mode").String())
					require.Equal(c, string(protocol.ProtocolImagesGenerations), gjson.Get(conversion, "client_protocol").String())
					require.Equal(c, string(protocol.ProtocolOpenAIResponses), gjson.Get(conversion, "upstream_protocol").String())
				} else if tc.provider.Platform == "openai" && tc.path == imagesPath {
					require.Empty(c, conversion)
				}
				require.InDelta(c, tc.cost, charged, 1e-9)
				require.InDelta(c, tc.cost, actual, 1e-11)
				require.Equal(c, 1, count)
				require.Equal(c, p.ID, providerID)
				require.JSONEq(c, fmt.Sprintf(`{"%s":1}`, tc.tier), breakdown)
				if tc.provider.Platform != "openai" || tc.path != imagesPath {
					require.Equal(c, tc.tier, resolution)
				}
				require.Equal(c, tc.tier, tier)
				require.Equal(c, tc.source, source)
			}, 3*time.Second, 20*time.Millisecond)
		})
	}
}

func settlementPNG(t *testing.T, edge int) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, edge, edge))))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

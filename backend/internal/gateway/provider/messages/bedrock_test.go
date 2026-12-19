package messages

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// bedrockCaptureTransport records prepared Bedrock request payloads and returns
// an in-memory Messages JSON response without network access.
type bedrockCaptureTransport struct {
	bodies [][]byte // captured outbound Bedrock request bodies
}

// stubBedrockGroupPolicies serves one static group policy view for Bedrock
// compatibility unit tests.
type stubBedrockGroupPolicies struct {
	view *routing.GroupPolicyView // returned policy snapshot for every group ID
}

// Do delegates to DoWithTLS with a nil TLS fingerprint profile.
func (t *bedrockCaptureTransport) Do(req *http.Request, proxyURL string, providerID int64, providerConcurrency int) (*http.Response, error) {
	return t.DoWithTLS(req, proxyURL, providerID, providerConcurrency, nil)
}

// DoWithTLS captures req.Body bytes and returns a valid nonstreaming Bedrock response.
func (t *bedrockCaptureTransport) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	t.bodies = append(t.bodies, raw)
	resp := `{"id":"msg_bedrock","type":"message","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":2}}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(resp)),
	}, nil
}

// TestResolveBedrockBetaTokensForRequest_BlocksGroupContext1M supplies the 1M
// context beta under a group with anthropic_context_1m_policy=block. Request
// preparation returns a BetaBlockedError before Bedrock conversion.
func TestResolveBedrockBetaTokensForRequest_BlocksGroupContext1M(t *testing.T) {
	svc := NewRuntime(Dependencies{}, Options{})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeBedrock}}
	ctx := requeststate.WithGroup(context.Background(), &routing.Group{
		ID:                       1,
		Status:                   billing.StatusActive,
		Hydrated:                 true,
		AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyBlock,
	})

	_, err := svc.bedrockBetaTokens(
		ctx,
		provider,
		protocolanthropic.BetaContext1M,
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		"us.anthropic.claude-opus-4-6-v1",
	)
	require.Error(t, err)
	var blocked *anthropic.BetaBlockedError
	require.ErrorAs(t, err, &blocked)
	require.Contains(t, blocked.Message, protocolanthropic.BetaContext1M)
}

// TestResolveBedrockBetaTokensForRequest_FiltersGroupContext1M supplies the 1M
// context beta under a group with anthropic_context_1m_policy=filter. The
// context-1m token disappears while other supported tokens remain.
func TestResolveBedrockBetaTokensForRequest_FiltersGroupContext1M(t *testing.T) {
	svc := NewRuntime(Dependencies{}, Options{})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeBedrock}}
	ctx := requeststate.WithGroup(context.Background(), &routing.Group{
		ID:                       2,
		Status:                   billing.StatusActive,
		Hydrated:                 true,
		AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyFilter,
	})

	betaTokens, err := svc.bedrockBetaTokens(
		ctx,
		provider,
		protocolanthropic.BetaContext1M+",computer-use-2025-11-24",
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		"us.anthropic.claude-opus-4-6-v1",
	)
	require.NoError(t, err)
	require.NotContains(t, betaTokens, protocolanthropic.BetaContext1M)
	require.Contains(t, betaTokens, "computer-use-2025-11-24")
}

// TestResolveBedrockBetaTokensForRequest_BlocksGroupFastSpeedInBody supplies
// speed="fast" in the body without a fast beta header under a group with
// anthropic_fast_policy=block. Preparation blocks the request with a
// BetaBlockedError targeting BetaFastMode.
func TestResolveBedrockBetaTokensForRequest_BlocksGroupFastSpeedInBody(t *testing.T) {
	svc := NewRuntime(Dependencies{}, Options{})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeBedrock}}
	ctx := requeststate.WithGroup(context.Background(), &routing.Group{
		ID:                  3,
		Status:              billing.StatusActive,
		Hydrated:            true,
		AnthropicFastPolicy: routing.GroupAnthropicFastPolicyBlock,
	})

	_, err := svc.bedrockBetaTokens(
		ctx,
		provider,
		"",
		[]byte(`{"speed":"fast","messages":[{"role":"user","content":"hi"}]}`),
		"us.anthropic.claude-opus-4-6-v1",
	)
	require.Error(t, err)
	var blocked *anthropic.BetaBlockedError
	require.ErrorAs(t, err, &blocked)
	require.Contains(t, blocked.Message, protocolanthropic.BetaFastMode)
}

// TestResolveBedrockBetaTokensForRequest_PassesUnrelatedBetas blocks
// context-1m while the body requests a computer-use tool. The resolved
// computer-use beta remains in the result because group policy only governs
// fast mode and 1M context.
func TestResolveBedrockBetaTokensForRequest_PassesUnrelatedBetas(t *testing.T) {
	svc := NewRuntime(Dependencies{}, Options{})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeBedrock}}
	ctx := requeststate.WithGroup(context.Background(), &routing.Group{
		ID:                       4,
		Status:                   billing.StatusActive,
		Hydrated:                 true,
		AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyBlock,
	})

	// The body injects computer-use, while the group blocks context-1m only.
	tokens, err := svc.bedrockBetaTokens(
		ctx,
		provider,
		"",
		[]byte(`{"tools":[{"type":"computer_20250124","name":"computer"}],"messages":[{"role":"user","content":"hi"}]}`),
		"us.anthropic.claude-opus-4-6-v1",
	)
	require.NoError(t, err)
	require.Contains(t, tokens, "computer-use-2025-11-24")
}

// TestBedrockAttempt_ForceClaude1hCacheByModelCapability runs Bedrock request
// preparation with forced one-hour Claude caching across TTL-capable Claude 4.6
// and older Claude 3.5 routes. It checks Claude 4.6 retains 1h on top-level,
// system, tool, and message markers while Claude 3.5 strips unsupported TTLs.
func TestBedrockAttempt_ForceClaude1hCacheByModelCapability(t *testing.T) {
	ctx := apikey.WithForceClaude1hCache(context.Background(), true)
	transport := &bedrockCaptureTransport{}
	svc := NewRuntime(Dependencies{Transport: transport}, Options{ResponseReadLimit: 1 << 20})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           701,
			Name:         "bedrock-apikey",
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeBedrock,
			Credentials: map[string]any{
				"auth_mode":  "apikey",
				"api_key":    "bedrock-key",
				"aws_region": "us-east-1",
			},
		},
	}

	makeBody := func(model string) []byte {
		return []byte(`{
			"model":"` + model + `",
			"max_tokens":64,
			"cache_control":{"type":"ephemeral","ttl":"5m"},
			"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],
			"tools":[{"name":"bash","cache_control":{"type":"ephemeral","ttl":"5m"},"input_schema":{"type":"object"}}],
			"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]
		}`)
	}

	boundary, err := newPrivateHTTPFixture(httptest.NewRecorder())
	require.NoError(t, err)
	boundary.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	opusBody := makeBody("claude-opus-4-6")
	_, err = svc.bedrock(ctx, boundary, &AttemptState{}, provider, &requeststate.ParsedRequest{
		Body:  requeststate.NewRequestBodyRef(opusBody),
		Model: "claude-opus-4-6",
	}, time.Now())
	require.NoError(t, err)
	require.Len(t, transport.bodies, 1)
	require.Equal(t, "1h", gjson.GetBytes(transport.bodies[0], "cache_control.ttl").String())
	require.Equal(t, "1h", gjson.GetBytes(transport.bodies[0], "system.0.cache_control.ttl").String())
	require.Equal(t, "1h", gjson.GetBytes(transport.bodies[0], "tools.0.cache_control.ttl").String())
	require.Equal(t, "1h", gjson.GetBytes(transport.bodies[0], "messages.0.content.0.cache_control.ttl").String())

	boundaryOld, err := newPrivateHTTPFixture(httptest.NewRecorder())
	require.NoError(t, err)
	boundaryOld.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	oldBody := makeBody("anthropic.claude-3-5-sonnet-20241022-v2:0")
	_, err = svc.bedrock(ctx, boundaryOld, &AttemptState{}, provider, &requeststate.ParsedRequest{
		Body:  requeststate.NewRequestBodyRef(oldBody),
		Model: "anthropic.claude-3-5-sonnet-20241022-v2:0",
	}, time.Now())
	require.NoError(t, err)
	require.Len(t, transport.bodies, 2)
	require.False(t, gjson.GetBytes(transport.bodies[1], "cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(transport.bodies[1], "system.0.cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(transport.bodies[1], "tools.0.cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(transport.bodies[1], "messages.0.content.0.cache_control.ttl").Exists())
}

// TestBedrockAttempt_PrepareNativeReplay exercises native Bedrock Messages
// forwarding continuity-carrier replay. Literal user "trc1:" text stays
// untouched, matching Anthropic envelopes restore vendor signatures, and
// foreign envelopes strip cleanly.
func TestBedrockAttempt_PrepareNativeReplay(t *testing.T) {
	anthCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeAnthropic,
		Data:   "EqQBBedrockSig",
		Text:   "Bedrock canonical thought.",
	})
	require.NoError(t, err)
	foreignCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeGemini,
		Data:   "CpEBGeminiSig",
	})
	require.NoError(t, err)

	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           709,
			Name:         "bedrock-replay",
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeBedrock,
			Credentials: map[string]any{
				"auth_mode":  "apikey",
				"api_key":    "bedrock-key",
				"aws_region": "us-east-1",
			},
		},
	}
	carrierBody := []byte(`{"model":"claude-opus-4-6","max_tokens":128,"messages":[{"role":"user","content":"keep trc1:plain:literal"},{"role":"assistant","content":[{"type":"thinking","thinking":"old","signature":"` + anthCarrier + `"},{"type":"thinking","thinking":"drop","signature":"` + foreignCarrier + `"},{"type":"text","text":"done"}]}]}`)

	transportOn := &bedrockCaptureTransport{}
	svcOn := NewRuntime(Dependencies{Transport: transportOn}, Options{ResponseReadLimit: 1 << 20})
	bOn, err := newPrivateHTTPFixture(httptest.NewRecorder())
	require.NoError(t, err)
	bOn.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	_, err = svcOn.bedrock(context.Background(), bOn, &AttemptState{}, provider, &requeststate.ParsedRequest{
		Body:  requeststate.NewRequestBodyRef(carrierBody),
		Model: "claude-opus-4-6",
	}, time.Now())
	require.NoError(t, err)
	require.Len(t, transportOn.bodies, 1)
	require.Equal(t, "EqQBBedrockSig", gjson.GetBytes(transportOn.bodies[0], "messages.1.content.0.signature").String())
	require.Equal(t, "Bedrock canonical thought.", gjson.GetBytes(transportOn.bodies[0], "messages.1.content.0.thinking").String())
	require.Equal(t, "text", gjson.GetBytes(transportOn.bodies[0], "messages.1.content.1.type").String())
	require.Contains(t, gjson.GetBytes(transportOn.bodies[0], "messages.0.content").String(), "trc1:plain:literal")
}

// GetGroupPolicy returns the configured policy snapshot without lookup errors.
func (s stubBedrockGroupPolicies) GetGroupPolicy(context.Context, int64) (*routing.GroupPolicyView, error) {
	return s.view, nil
}

// TestBedrockAttempt_StripsFastSpeedOnNativeMessages forwards a native Bedrock
// Messages request containing speed="fast" under the default filter policy. The
// outbound Bedrock payload omits the unsupported speed field so AWS does not
// reject the request body.
func TestBedrockAttempt_StripsFastSpeedOnNativeMessages(t *testing.T) {
	transport := &bedrockCaptureTransport{}
	svc := NewRuntime(Dependencies{Transport: transport}, Options{ResponseReadLimit: 1 << 20})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           710,
			Name:         "bedrock-speed-strip",
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeBedrock,
			Credentials: map[string]any{
				"auth_mode":  "apikey",
				"api_key":    "bedrock-key",
				"aws_region": "us-east-1",
			},
		},
	}

	boundary, err := newPrivateHTTPFixture(httptest.NewRecorder())
	require.NoError(t, err)
	boundary.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	boundary.Request.Header.Set("anthropic-beta", protocolanthropic.BetaFastMode)

	fastBody := []byte(`{"model":"claude-opus-4-6","max_tokens":64,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`)
	_, err = svc.bedrock(context.Background(), boundary, &AttemptState{}, provider, &requeststate.ParsedRequest{
		Body:  requeststate.NewRequestBodyRef(fastBody),
		Model: "claude-opus-4-6",
	}, time.Now())
	require.NoError(t, err)
	require.Len(t, transport.bodies, 1)
	require.False(t, gjson.GetBytes(transport.bodies[0], "speed").Exists())
}

// TestPrepareBedrockCompatibility_PreservesBlockedBetaTokens enables Bedrock CC
// compatibility alongside group block policies for Fast Mode and 1M Context.
// Header preparation retains blocked tokens so downstream bedrockBetaTokens
// rejects the request with BetaBlockedError instead of silently stripping them.
func TestPrepareBedrockCompatibility_PreservesBlockedBetaTokens(t *testing.T) {
	groupID := int64(42)
	svc := NewRuntime(Dependencies{
		GroupPolicies: stubBedrockGroupPolicies{
			view: &routing.GroupPolicyView{
				GroupRoutingPolicy: accessview.GroupRoutingPolicy{
					FeaturesConfig: map[string]any{"bedrock_cc_compat": true},
				},
			},
		},
	}, Options{})
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeBedrock,
		},
	}

	t.Run("preserves blocked fast-mode header token", func(t *testing.T) {
		ctx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                  groupID,
			Status:              billing.StatusActive,
			Hydrated:            true,
			AnthropicFastPolicy: routing.GroupAnthropicFastPolicyBlock,
		})
		headers := http.Header{"Anthropic-Beta": []string{protocolanthropic.BetaFastMode}}
		body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)

		prepared := svc.PrepareBedrockCompatibility(ctx, headers, body, "claude-opus-4-6", provider, &groupID)
		require.True(t, anthropic.ContainsBetaToken(headers.Get("anthropic-beta"), protocolanthropic.BetaFastMode))

		_, err := svc.bedrockBetaTokens(ctx, provider, headers.Get("anthropic-beta"), prepared, "us.anthropic.claude-opus-4-6-v1")
		require.Error(t, err)
		var blocked *anthropic.BetaBlockedError
		require.ErrorAs(t, err, &blocked)
		require.Contains(t, blocked.Message, protocolanthropic.BetaFastMode)
	})

	t.Run("preserves blocked context-1m header token on non-1m model", func(t *testing.T) {
		ctx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                       groupID,
			Status:                   billing.StatusActive,
			Hydrated:                 true,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyBlock,
		})
		headers := http.Header{"Anthropic-Beta": []string{protocolanthropic.BetaContext1M}}
		body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)

		prepared := svc.PrepareBedrockCompatibility(ctx, headers, body, "anthropic.claude-3-5-sonnet-20241022-v2:0", provider, &groupID)
		require.True(t, anthropic.ContainsBetaToken(headers.Get("anthropic-beta"), protocolanthropic.BetaContext1M))

		_, err := svc.bedrockBetaTokens(ctx, provider, headers.Get("anthropic-beta"), prepared, "anthropic.claude-3-5-sonnet-20241022-v2:0")
		require.Error(t, err)
		var blocked *anthropic.BetaBlockedError
		require.ErrorAs(t, err, &blocked)
		require.Contains(t, blocked.Message, protocolanthropic.BetaContext1M)
	})
}

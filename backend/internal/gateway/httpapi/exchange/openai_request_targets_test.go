package exchange

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	billingcore "github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	anthropicupstream "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// openai_request_targets_test.go verifies Chat and native Anthropic request
// target preparation, header finalization, developer-role normalization, and
// DeepSeek per-user digest injection. Raw Chat finalizes headers immediately
// before its transport sends the request, so recording transports capture final
// wire headers and body bytes across OpenCode, OpenAI, and DeepSeek providers.

// openCodeSessionHTTPUpstream records the outgoing Chat request and returns
// empty JSON.
type openCodeSessionHTTPUpstream struct {
	// request retains the supplied request pointer for assertions after
	// SendChat. The test reads its final headers once the synchronous
	// exchange completes.
	request *http.Request
}

// Do records the outgoing request and supplies a successful JSON response. The
// fixture retains the request pointer for header assertions; callers own the
// returned synthetic response body and close it after inspection.
func (u *openCodeSessionHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.request = req
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{}`)),
	}, nil
}

// DoWithTLS delegates TLS-aware fixture exchanges to the same request recording
// path.
func (u *openCodeSessionHTTPUpstream) DoWithTLS(req *http.Request, proxyURL string, providerID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, providerID, concurrency)
}

// TestOpenCodeSessionForwardedByRawChatCompletionsAfterProviderOverride sends
// Chat with conflicting conversation metadata. It checks the recorded transport
// request contains one caller-supplied OpenCode session header after provider
// overrides.
func TestOpenCodeSessionForwardedByRawChatCompletionsAfterProviderOverride(t *testing.T) {
	upstream := &openCodeSessionHTTPUpstream{}
	svc := openCodeSessionTestService()
	svc.Requests.Transport = upstream
	if svc.Grok != nil {
		svc.Grok.Transport = svc.Requests.Transport
	}
	provider := openCodeSessionTestProvider("https://opencode.ai/zen/v1")
	c := newOpenCodeSessionTestContext(t, "conversation-789")

	resp, err := svc.Requests.SendChat(
		context.Background(), c, provider,
		"https://opencode.ai/zen/v1/chat/completions", []byte(`{"model":"gpt-5"}`),
		false, "token", "", "",
	)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.NotNil(t, upstream.request)
	requireSingleOpenCodeSessionHeader(t, upstream.request.Header, "conversation-789")
}

// TestSendChat_NormalizesDeepSeekDeveloperMessages sends both developer
// content forms alongside a tool exchange. It checks the exact outgoing body
// for DeepSeek and preserves the original bytes for an OpenAI target.
func TestSendChat_NormalizesDeepSeekDeveloperMessages(t *testing.T) {
	const body = `{
		"model":"deepseek-v4-pro","stream":true,
		"messages":[
			{"role":"developer","name":"policy","content":"Keep the word developer."},
			{"role":"user","content":"Look this up."},
			{"role":"assistant","content":null,"reasoning_content":"Use lookup","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"found"},
			{"role":"developer","content":[{"type":"text","text":"Keep the result. "},{"type":"text","text":"Cite it."}]}
		],
		"metadata":{"role":"developer","large_id":9007199254740993}
	}`
	const deepseekBody = `{
		"model":"deepseek-v4-pro","stream":true,
		"messages":[
			{"role":"system","name":"policy","content":"Keep the word developer."},
			{"role":"user","content":"Look this up."},
			{"role":"assistant","content":null,"reasoning_content":"Use lookup","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"found"},
			{"role":"system","content":"Keep the result. \n\nCite it."}
		],
		"metadata":{"role":"developer","large_id":9007199254740993}
	}`

	for platform, want := range map[string]string{
		capability.PlatformDeepseek: deepseekBody,
		capability.PlatformOpenAI:   body,
	} {
		t.Run(platform, func(t *testing.T) {
			upstream := &auxiliaryHTTPRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("")),
			}}
			svc := newResponsesFixture(responsesFixtureInputs{options: protocolHTTPOptions(), transport: upstream})
			provider := adaptiveProtocolTestProvider(platform, nil)
			requestBody := []byte(body)
			c := adaptiveProtocolTestContext("/v1/chat/completions", requestBody)

			resp, err := svc.Requests.SendChat(
				t.Context(), c, provider, "http://chat.example/v1/chat/completions",
				requestBody, true, "token", "", "",
			)

			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, want, string(upstream.lastBody))
			require.Equal(t, body, string(requestBody))
		})
	}
}

// TestOpenAIRequests_DeepSeekChatAndAnthropicUserIDSwitch sends authenticated
// Chat and native Anthropic Messages payloads through SendChat and
// BuildAnthropic with default-on and explicitly disabled DeepSeek providers.
// Enabled DeepSeek requests must inject user_id on Chat and metadata.user_id on
// Messages, while disabled DeepSeek and OpenAI targets preserve original bytes.
func TestOpenAIRequests_DeepSeekChatAndAnthropicUserIDSwitch(t *testing.T) {
	hashKey := apikey.DeriveHeaderIdentityHashKey("targets-deepseek-user-id-secret")
	groupID := int64(33)
	access := apikey.NewTaskAccessSnapshot(71, 902, &groupID, hashKey)
	authCtx := apikey.WithAccessSnapshot(t.Context(), access)

	upstream := &auxiliaryHTTPRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("")),
	}}
	svc := newResponsesFixture(responsesFixtureInputs{options: protocolHTTPOptions(), transport: upstream})

	dsDefault := adaptiveProtocolTestProvider(capability.PlatformDeepseek, nil)
	dsDefault.Record.ID = 3729
	wantDigest := access.ScopedIdentityHash(3729, "user", 71)
	require.Len(t, wantDigest, 32)

	chatBody := []byte(`{"model":"deepseek-flash","user":"alice@example.com","messages":[{"role":"user","content":"hi"}]}`)
	c := adaptiveProtocolTestContext("/v1/chat/completions", chatBody)
	resp, err := svc.Requests.SendChat(
		authCtx, c, dsDefault, "https://api.deepseek.com/chat/completions",
		chatBody, false, "ds-token", "", "",
	)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, wantDigest, gjson.GetBytes(upstream.lastBody, "user_id").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "user").Exists())

	// Verify fallback to c.Request.Context() when a background ctx is supplied.
	cWithAuth := adaptiveProtocolTestContext("/v1/messages", nil)
	cWithAuth.Request = cWithAuth.Request.WithContext(authCtx)
	msgBody := []byte(`{"model":"deepseek-flash","max_tokens":128,"metadata":{"user_id":"{\"device_id\":\"cc\"}"},"messages":[{"role":"user","content":"hi"}]}`)
	req, preparedMsg, err := svc.Requests.BuildAnthropic(
		context.Background(), cWithAuth, dsDefault, msgBody, "ds-token", "https://api.deepseek.com/anthropic/v1/messages",
	)
	require.NoError(t, err)
	sentMsg, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, sentMsg, preparedMsg)
	require.Equal(t, wantDigest, gjson.GetBytes(sentMsg, "metadata.user_id").String())

	// Turning deepseek_user_id_enabled off preserves caller payloads verbatim.
	dsDisabled := adaptiveProtocolTestProvider(capability.PlatformDeepseek, nil)
	dsDisabled.Record.ID = 3729
	dsDisabled.Record.Extra = map[string]any{providercore.DeepSeekUserIDEnabledExtraKey: false}

	resp, err = svc.Requests.SendChat(
		authCtx, c, dsDisabled, "https://api.deepseek.com/chat/completions",
		chatBody, false, "ds-token", "", "",
	)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.False(t, gjson.GetBytes(upstream.lastBody, "user_id").Exists())
	require.Equal(t, "alice@example.com", gjson.GetBytes(upstream.lastBody, "user").String())

	_, disabledMsg, err := svc.Requests.BuildAnthropic(
		authCtx, cWithAuth, dsDisabled, msgBody, "ds-token", "https://api.deepseek.com/anthropic/v1/messages",
	)
	require.NoError(t, err)
	require.Equal(t, `{"device_id":"cc"}`, gjson.GetBytes(disabledMsg, "metadata.user_id").String())
}

// TestOpenAIRequests_BuildAnthropicEnforcesGroupBetaAndFastPolicies verifies
// that compatible-platform Anthropic Messages requests enforce group
// anthropic_fast_policy and anthropic_context_1m_policy (plus Key force-off)
// across body fields, mixed-case client headers, and provider overrides.
func TestOpenAIRequests_BuildAnthropicEnforcesGroupBetaAndFastPolicies(t *testing.T) {
	svc := newResponsesFixture(responsesFixtureInputs{options: protocolHTTPOptions()})
	newCompat := func(overrideBeta string) *gatewayprovider.ExecutionProvider {
		p := adaptiveProtocolTestProvider(capability.PlatformOpenCode, nil)
		if overrideBeta != "" {
			if p.Record.Credentials == nil {
				p.Record.Credentials = map[string]any{}
			}
			p.Record.Credentials["header_override_enabled"] = true
			p.Record.Credentials["header_overrides"] = map[string]any{"anthropic-beta": overrideBeta}
		}
		return p
	}
	fastBody := []byte(`{"model":"claude-opus-4-6","speed":"fast","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
	plainBody := []byte(`{"model":"claude-opus-4-6","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)

	t.Run("filter strips fast and 1m from headers, body, and provider override", func(t *testing.T) {
		ctx := requeststate.WithGroup(t.Context(), &routing.Group{
			ID:                       301,
			Status:                   billingcore.StatusActive,
			Hydrated:                 true,
			AnthropicFastPolicy:      routing.GroupAnthropicFastPolicyFilter,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyFilter,
		})
		c := adaptiveProtocolTestContext("/v1/messages", nil)
		c.Request.Header.Add("Anthropic-Beta", anthropic.BetaFastMode+",interleaved-thinking-2025-05-14")
		c.Request.Header["ANTHROPIC-BETA"] = []string{anthropic.BetaContext1M}

		prov := newCompat(anthropic.BetaFastMode + "," + anthropic.BetaContext1M + ",interleaved-thinking-2025-05-14")
		req, prepared, err := svc.Requests.BuildAnthropic(ctx, c, prov, fastBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(prepared, "speed").Exists())
		require.Equal(t, "interleaved-thinking-2025-05-14", anthropicupstream.GetHeaderRaw(req.Header, "anthropic-beta"))
		require.Empty(t, map[string][]string(req.Header)["ANTHROPIC-BETA"])
		// Inbound headers remain unmodified.
		require.Contains(t, c.Request.Header.Get("Anthropic-Beta"), anthropic.BetaFastMode)
	})

	t.Run("block rejects body speed, client header, and provider override including gin fallback ctx", func(t *testing.T) {
		groupCtx := requeststate.WithGroup(t.Context(), &routing.Group{
			ID:                       302,
			Status:                   billingcore.StatusActive,
			Hydrated:                 true,
			AnthropicFastPolicy:      routing.GroupAnthropicFastPolicyBlock,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyBlock,
		})
		var blocked *anthropicupstream.BetaBlockedError

		c := adaptiveProtocolTestContext("/v1/messages", nil)
		c.Request = c.Request.WithContext(groupCtx)
		_, _, err := svc.Requests.BuildAnthropic(context.Background(), c, newCompat(""), fastBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.ErrorAs(t, err, &blocked)

		cBeta := adaptiveProtocolTestContext("/v1/messages", nil)
		cBeta.Request.Header.Set("anthropic-beta", anthropic.BetaContext1M)
		_, _, err = svc.Requests.BuildAnthropic(groupCtx, cBeta, newCompat(""), plainBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.ErrorAs(t, err, &blocked)

		cOverride := adaptiveProtocolTestContext("/v1/messages", nil)
		_, _, err = svc.Requests.BuildAnthropic(groupCtx, cOverride, newCompat(anthropic.BetaFastMode), plainBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.ErrorAs(t, err, &blocked)
	})

	t.Run("follow_request allows fast while force_off strips and force_fast does not inject", func(t *testing.T) {
		followCtx := requeststate.WithGroup(t.Context(), &routing.Group{
			ID:                  303,
			Status:              billingcore.StatusActive,
			Hydrated:            true,
			AnthropicFastPolicy: routing.GroupAnthropicFastPolicyFollowRequest,
		})
		c := adaptiveProtocolTestContext("/v1/messages", nil)
		c.Request.Header.Set("anthropic-beta", anthropic.BetaFastMode)
		req, prepared, err := svc.Requests.BuildAnthropic(followCtx, c, newCompat(""), fastBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.NoError(t, err)
		require.Equal(t, "fast", gjson.GetBytes(prepared, "speed").String())
		require.Equal(t, anthropic.BetaFastMode, anthropicupstream.GetHeaderRaw(req.Header, "anthropic-beta"))

		forceOffCtx := modelinput.WithAPIKeyFastModePolicy(followCtx, apikey.APIKeyFastModePolicyForceOff)
		reqOff, preparedOff, err := svc.Requests.BuildAnthropic(forceOffCtx, c, newCompat(anthropic.BetaFastMode), fastBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(preparedOff, "speed").Exists())
		require.Empty(t, anthropicupstream.GetHeaderRaw(reqOff.Header, "anthropic-beta"))

		forceFastCtx := requeststate.WithGroup(t.Context(), &routing.Group{
			ID:                  304,
			Status:              billingcore.StatusActive,
			Hydrated:            true,
			AnthropicFastPolicy: routing.GroupAnthropicFastPolicyForceFast,
		})
		cPlain := adaptiveProtocolTestContext("/v1/messages", nil)
		reqForce, preparedForce, err := svc.Requests.BuildAnthropic(forceFastCtx, cPlain, newCompat(""), plainBody, "sk-opencode", "https://opencode.ai/zen/v1/messages")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(preparedForce, "speed").Exists())
		require.Empty(t, anthropicupstream.GetHeaderRaw(reqForce.Header, "anthropic-beta"))
	})
}

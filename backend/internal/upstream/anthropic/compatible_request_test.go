package anthropic

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// TestNativeAnthropicTargetURLKeepsProtocolVersion covers root, relay prefix,
// versioned and complete Messages endpoints. The resulting request path must
// contain exactly one protocol version while retaining the configured prefix.
func TestNativeAnthropicTargetURLKeepsProtocolVersion(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.anthropic.com":                  "https://api.anthropic.com/v1/messages",
		"https://relay.example/prefix/anthropic":     "https://relay.example/prefix/anthropic/v1/messages",
		"https://opencode.ai/inference/anthropic/v1": "https://opencode.ai/inference/anthropic/v1/messages",
		"https://relay.example/prefix/v1/":           "https://relay.example/prefix/v1/messages",
		"https://relay.example/prefix/v1/messages":   "https://relay.example/prefix/v1/messages",
	} {
		got, err := NativeAnthropicTargetURL(1, base, func(value string) (string, error) { return value, nil })
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

// TestBuildNativeAnthropicRequest_PolicyAndOverrideEnforcement verifies that
// ApplyPolicy and CheckFinalBeta strip filtered beta tokens from incoming
// multi-value headers and provider overrides, sanitize dependent fast speed,
// and reject blocked overrides.
func TestBuildNativeAnthropicRequest_PolicyAndOverrideEnforcement(t *testing.T) {
	baseOpts := func(headers http.Header, override string) NativeAnthropicRequestOptions {
		return NativeAnthropicRequestOptions{
			Headers:   headers,
			GetHeader: GetHeaderRaw,
			OverrideValue: func(name string) (string, bool) {
				if name == "anthropic-beta" && override != "" {
					return override, true
				}
				return "", false
			},
			Sanitize:      SanitizeAnthropicBodyForBetaTokens,
			AllowedHeader: func(key string) bool { return AllowedHeaders[key] },
			WireCasing:    ResolveWireCasing,
			AddHeader:     AddHeaderRaw,
			SetHeader:     SetHeaderRaw,
			AuthHeader:    func(h http.Header, key string) { SetAPIKeyAuthHeader(h, false, key) },
			ApplyOverrides: func(h http.Header) {
				if override != "" {
					SetHeaderRaw(h, "anthropic-beta", override)
				}
			},
		}
	}

	opts := baseOpts(http.Header{
		"Anthropic-Beta": {protocolanthropic.BetaFastMode + ",interleaved-thinking-2025-05-14"},
		"ANTHROPIC-BETA": {protocolanthropic.BetaContext1M},
	}, protocolanthropic.BetaFastMode+","+protocolanthropic.BetaContext1M+",interleaved-thinking-2025-05-14")
	opts.ApplyPolicy = func(_ context.Context, body []byte, hdrs http.Header) ([]byte, http.Header, map[string]struct{}, error) {
		return body, hdrs, map[string]struct{}{protocolanthropic.BetaFastMode: {}, protocolanthropic.BetaContext1M: {}}, nil
	}
	req, wire, err := BuildNativeAnthropicRequest(t.Context(), []byte(`{"model":"claude-opus-4-6","speed":"fast"}`), "sk-test", "https://relay.example/v1/messages", opts)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(wire, "speed").Exists())
	require.Equal(t, "interleaved-thinking-2025-05-14", GetHeaderRaw(req.Header, "anthropic-beta"))
	require.Empty(t, map[string][]string(req.Header)["ANTHROPIC-BETA"])

	emptyOpts := baseOpts(http.Header{"Anthropic-Beta": {protocolanthropic.BetaContext1M}}, "")
	emptyOpts.ApplyPolicy = func(_ context.Context, body []byte, hdrs http.Header) ([]byte, http.Header, map[string]struct{}, error) {
		return body, hdrs, map[string]struct{}{protocolanthropic.BetaContext1M: {}}, nil
	}
	emptyReq, _, err := BuildNativeAnthropicRequest(t.Context(), []byte(`{"model":"claude-opus-4-6"}`), "sk-test", "https://relay.example/v1/messages", emptyOpts)
	require.NoError(t, err)
	require.Empty(t, GetHeaderRaw(emptyReq.Header, "anthropic-beta"))
	_, hasKey := map[string][]string(emptyReq.Header)["anthropic-beta"]
	require.False(t, hasKey)

	blockOpts := baseOpts(http.Header{}, protocolanthropic.BetaContext1M)
	blockOpts.CheckFinalBeta = func(_ context.Context, beta string) error {
		//nolint:revive // CheckGroupBetaPolicyBlockForTokens returns a concrete pointer; returning a nil pointer directly would produce a non-nil error interface.
		if err := CheckGroupBetaPolicyBlockForTokens(GroupBetaPolicy{Context1MPolicy: "block"}, []string{beta}); err != nil {
			return err
		}
		return nil
	}
	_, _, err = BuildNativeAnthropicRequest(t.Context(), []byte(`{"model":"claude-opus-4-6"}`), "sk-test", "https://relay.example/v1/messages", blockOpts)
	var blocked *BetaBlockedError
	require.ErrorAs(t, err, &blocked)
}

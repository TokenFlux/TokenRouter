package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// text_apikey_test_execution.go constructs and executes fixed-protocol Kimi,
// Zhipu, DeepSeek and MiniMax probes using the final model chosen by the caller.

// Execute sends one fixed-protocol request. The caller already resolved aliases.
// The selected operation resolves its own endpoint and sampling attributes.
// Messages, Responses, and Chat use their existing payloads and stream
// readers, while platform continuation policy controls Responses storage
// fields. The executor owns response-body cleanup and preserves the original
// run's cancellation and event sink.
func (s *NativeProtocolTest) Execute(
	c *TestRun,
	value *providercore.Record,
	modelID string,
	prompt string,
) error {
	if value == nil || value.Type != capability.ProviderTypeAPIKey {
		return (TestStreamOutput{}).Error(c, "Text protocol tests require an API Key provider")
	}
	apiKey := strings.TrimSpace(value.GetCredential("api_key"))
	if apiKey == "" {
		return (TestStreamOutput{}).Error(c, "No API key available")
	}
	testModelID := strings.TrimSpace(modelID)
	if testModelID == "" {
		return (TestStreamOutput{}).Error(c, "No test model available")
	}

	ctx := c.Context
	apiProtocol := (providercore.ProtocolTarget{Record: value, Protocol: c.ProtocolRoute.UpstreamProtocol}).GetAPIProtocol()
	if c.ProtocolRoute.ClientProtocol != "" {
		if _, err := resolveProbeType(ctx, s.Attributes, value, c.GroupID, testModelID, string(c.ProtocolRoute.UpstreamProtocol), providercore.ProviderTestTypeText); err != nil {
			return (TestStreamOutput{}).Error(c, err.Error())
		}
	}
	var (
		apiURL  string
		payload any
		wire    protocol.ProtocolID
	)
	switch apiProtocol {
	case providercore.APIProtocolAnthropic:
		baseURL, err := s.ValidateURL((providercore.ProtocolTarget{Record: value}).GetAnthropicProtocolBaseURL())
		if err != nil {
			return (TestStreamOutput{}).Error(c, fmt.Sprintf("Invalid base URL: %s", err.Error()))
		}
		if hint := messagesBaseURLMisconfigHint(baseURL); hint != "" {
			return (TestStreamOutput{}).Error(c, hint)
		}
		apiURL = httpclient.BuildOpenAIEndpointURL(baseURL, "/v1/messages")
		wire = protocol.ProtocolAnthropicMessages
		payload, err = claude.TestPayloadWithPrompt(testModelID, prompt)
		if err != nil {
			return (TestStreamOutput{}).Error(c, "Failed to create test payload")
		}
	case providercore.APIProtocolResponses:
		baseURL, err := s.ValidateURL((providercore.ProtocolTarget{Record: value, Protocol: c.ProtocolRoute.UpstreamProtocol}).GetOpenAIBaseURL())
		if err != nil {
			return (TestStreamOutput{}).Error(c, fmt.Sprintf("Invalid base URL: %s", err.Error()))
		}
		apiURL = responsesProbeURL(value.Platform, baseURL)
		responsesPayload := openai.TestResponsesPayload(testModelID, prompt, false)
		// Kimi and DeepSeek Responses probes are stateless connection checks.
		// Disable response storage in the outgoing native payload before it
		// reaches the platform endpoint.
		responsesPayload["store"] = false
		wire = protocol.ProtocolOpenAIResponses
		payload = responsesPayload
	default:
		baseURL, err := s.ValidateURL((providercore.ProtocolTarget{Record: value, Protocol: c.ProtocolRoute.UpstreamProtocol}).GetOpenAIBaseURL())
		if err != nil {
			return (TestStreamOutput{}).Error(c, fmt.Sprintf("Invalid base URL: %s", err.Error()))
		}
		apiURL = httpclient.BuildOpenAIEndpointURL(baseURL, "/v1/chat/completions")
		wire = protocol.ProtocolOpenAIChatCompletions
		payload = openai.TestChatCompletionsPayload(testModelID, prompt)
	}
	if object, ok := payload.(map[string]any); ok {
		if err := applyProbeSampling(c, s.Attributes, value, testModelID, string(c.ProtocolRoute.UpstreamProtocol), object); err != nil {
			return (TestStreamOutput{}).Error(c, err.Error())
		}
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return (TestStreamOutput{}).Error(c, "Failed to create test payload")
	}

	c.Begin(true)
	(TestStreamOutput{}).SendEvent(c, providercore.TestEvent{Type: "test_start", Model: testModelID})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return (TestStreamOutput{}).Error(c, "Failed to create request")
	}
	req = req.WithContext(upstream.WithHTTPUpstreamProfile(req.Context(), upstream.HTTPUpstreamProfileOpenAI))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if apiProtocol == providercore.APIProtocolAnthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
		claude.SetAPIKeyAuthHeader(req.Header, value.GetAnthropicAPIKeyAuthScheme() == providercore.AnthropicAPIKeyAuthSchemeAuthorizationBearer, apiKey)
	} else {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	ApplyProviderHeaderOverrides(value, req.Header)

	resp, err := s.send(req, value)
	if err != nil {
		return (TestStreamOutput{}).Error(c, fmt.Sprintf("Request failed: %s", err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// Keep available non-OK response bytes for probe diagnostics even if reading
		// fails. The selected endpoint's status remains the reported failure.
		body, _ := io.ReadAll(resp.Body)
		errMsg := fmt.Sprintf("API returned %d: %s", resp.StatusCode, string(body))
		if (apiProtocol == providercore.APIProtocolAnthropic && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden)) && s.Store != nil {
			// Record native Messages authentication rejection when storage is
			// configured. A failed state write does not replace the upstream failure
			// already being returned by the probe.
			_ = s.Store.SetError(ctx, value.ID, errMsg)
		}
		return (TestStreamOutput{}).Error(c, errMsg)
	}
	return (TestStreamOutput{}).Preview(c, resp.Body, wire)
}

// responsesProbeURL returns the platform-specific Responses endpoint under the
// supplied root. DeepSeek uses the unversioned responses suffix, while other
// platforms use v1; endpoint construction retains supported version and path
// prefixes.
func responsesProbeURL(platform, base string) string {
	return httpclient.BuildOpenAIEndpointURL(base, providercore.ResponsesOperationPath(platform))
}

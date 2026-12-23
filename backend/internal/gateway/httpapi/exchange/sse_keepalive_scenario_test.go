package exchange

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	httptestkit "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/testkit"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// keepaliveDelayedBody delays its first read while preserving the fixture payload.
type keepaliveDelayedBody struct {
	io.Reader         // remaining upstream payload bytes
	beforeRead func() // first-read wait assertion
}

// Read invokes the first-read hook once before consuming any upstream payload.
func (r *keepaliveDelayedBody) Read(p []byte) (int, error) {
	if r.beforeRead != nil {
		r.beforeRead()
		r.beforeRead = nil
	}
	return r.Reader.Read(p)
}

// TestDownstreamSSEKeepaliveThinkingWait returns headers immediately but delays
// the first upstream event. Staged Responses, Grok and Anthropic conversion
// must deliver downstream heartbeats before any provider content becomes available.
func TestDownstreamSSEKeepaliveThinkingWait(t *testing.T) {
	for _, name := range []string{"responses", "grok", "anthropic conversion"} {
		conversion := name == "anthropic conversion"
		t.Run(name, func(t *testing.T) {
			httptestkit.RunStream(t, "/v1/messages", protocol.ProtocolOpenAIResponses, "", true, gatewayhttp.TextRequestTiming(), gatewayhttp.DownstreamSSEKeepalive(10*time.Millisecond, 0), func(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder) {
				payload := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
				if conversion {
					payload = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"role\":\"assistant\",\"model\":\"model\",\"content\":[],\"usage\":{\"input_tokens\":1}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				}
				client := &http.Client{Transport: httptestkit.RoundTripFunc(func(*http.Request) (*http.Response, error) {
					body := &keepaliveDelayedBody{Reader: strings.NewReader(payload), beforeRead: func() {
						time.Sleep(25 * time.Millisecond)
						synctest.Wait()
						if !strings.Contains(rec.Body.String(), ": keepalive\n\n") {
							t.Error("downstream heartbeat missing before the first upstream event")
						}
					}}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(body)}, nil
				})}
				req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, "https://upstream.test", nil)
				require.NoError(t, err)
				resp, err := timing.Do(client, req)
				require.NoError(t, err)
				defer func() { require.NoError(t, resp.Body.Close()) }()
				timing.ObserveResponse(req.Context(), resp)
				if conversion {
					ex, exErr := convert.NewExchange(
						[]byte(`{"model":"model","stream":true,"input":"hi"}`),
						convert.Options{
							Route: convert.Route{
								Client:   protocol.ProtocolOpenAIResponses,
								Upstream: protocol.ProtocolAnthropicMessages,
							},
						},
					)
					require.NoError(t, exErr)
					_, exErr = ex.UpstreamRequest()
					require.NoError(t, exErr)
					fixture := newResponsesFixture(responsesFixtureInputs{})
					targetProv := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformAnthropic}}
					_, err = anthropic.ReadConvertedStreaming(
						req.Context(),
						resp,
						upstream.NewDeferredOutputContext(gatewayhttp.NewResponseSink(c)),
						ex,
						fixture.Output.ConvertedAnthropicOptions(c, targetProv, resp, protocol.ProtocolOpenAIResponses, "model", "model", "model", 0),
						"model",
						"model",
						time.Now(),
					)
				} else {
					fixture := newResponsesFixture(responsesFixtureInputs{})
					platform := capability.PlatformOpenAI
					if name == "grok" {
						platform = capability.PlatformGrok
					}
					_, err = fixture.Output.ReadStreamObservation(req.Context(), resp, c, &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: platform}}, time.Now(), "model", "model", "")
				}
				require.NoError(t, err)
			})
		})
	}
}

// TestDownstreamSSEKeepaliveIgnoresUpstreamHeartbeatCadence sends upstream comments
// more frequently than downstream beats. Those reads renew the stall clock,
// while clients still receive local heartbeats before the first business event.
func TestDownstreamSSEKeepaliveIgnoresUpstreamHeartbeatCadence(t *testing.T) {
	httptestkit.RunStream(t, "/v1/messages", protocol.ProtocolOpenAIResponses, "", true, gatewayhttp.TextRequestTiming(), gatewayhttp.DownstreamSSEKeepalive(10*time.Millisecond, 12*time.Millisecond), func(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder) {
		reader, writer := io.Pipe()
		defer func() { require.NoError(t, reader.Close()) }()
		go func() {
			defer func() { _ = writer.Close() }()
			for range 8 {
				time.Sleep(5 * time.Millisecond)
				_, _ = io.WriteString(writer, ": upstream-only-marker\n\n")
			}
			_, _ = io.WriteString(writer, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"content\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_active\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
		}()
		client := &http.Client{Transport: httptestkit.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: reader}, nil
		})}
		req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, "https://upstream.test", nil)
		require.NoError(t, err)
		resp, err := timing.Do(client, req)
		require.NoError(t, err)
		timing.ObserveResponse(req.Context(), resp)
		fixture := newResponsesFixture(responsesFixtureInputs{})
		_, err = fixture.Output.ReadStreamObservation(req.Context(), resp, c, &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenAI}}, time.Now(), "model", "model", "")
		require.NoError(t, err)
		synctest.Wait()
		body := rec.Body.String()
		require.NotContains(t, body, "upstream-only-marker")
		require.GreaterOrEqual(t, strings.Count(body, ": keepalive\n\n"), 2)
		require.Less(t, strings.Index(body, ": keepalive"), strings.Index(body, "response.output_text.delta"))
	})
}

// TestDownstreamSSEKeepaliveHeaderWaitDirectHTTPErrorsEmitSSE triggers direct
// single-attempt error adapters after DownstreamSSEKeepalive commits an event
// stream. Every adapter across Anthropic, OpenAI, Gemini, Antigravity, and
// local policy checks must emit valid SSE error frames and stop further beats.
func TestDownstreamSSEKeepaliveHeaderWaitDirectHTTPErrorsEmitSSE(t *testing.T) {
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{ID: 1, Name: "fixture", Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey},
	}
	geminiProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{ID: 2, Name: "gemini-fixture", Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey},
	}
	antigravityProvider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{ID: 3, Name: "ag-fixture", Platform: capability.PlatformAntigravity, Type: capability.ProviderTypeAPIKey},
	}
	badReqBody := []byte(`{"error":{"type":"invalid_request_error","code":"invalid_param","message":"bad input"}}`)

	cases := []struct {
		name      string              // adapter scenario label
		path      string              // client request endpoint
		proto     protocol.ProtocolID // client wire protocol
		wantToken string              // expected terminal SSE marker
		wantCode  int                 // expected recorded Ops status
		emit      func(*gin.Context)  // direct error adapter invocation
	}{
		{
			name:      "AnthropicForwardErrorOutput.Message",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				(gatewayhttp.AnthropicForwardErrorOutput{Context: c}).Message(http.StatusBadRequest, "invalid_request_error", "bad messages input")
			},
		},
		{
			name:      "AnthropicForwardErrorOutput.Raw",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `"type":"error"`,
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				(gatewayhttp.AnthropicForwardErrorOutput{Context: c}).Raw(http.StatusBadRequest, badReqBody)
			},
		},
		{
			name:      "WriteForwardAnthropicError",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardAnthropicError(c, http.StatusBadRequest, "invalid_request_error", "bad input")
			},
		},
		{
			name:      "WriteForwardAnthropicErrorBody",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardAnthropicErrorBody(c, http.StatusBadRequest, badReqBody)
			},
		},
		{
			name:      "WriteForwardChatError",
			path:      gatewayhttp.EndpointChatCompletions,
			proto:     protocol.ProtocolOpenAIChatCompletions,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardChatError(c, http.StatusBadRequest, "invalid_request_error", "bad chat input")
			},
		},
		{
			name:      "WriteForwardChatErrorBody",
			path:      gatewayhttp.EndpointChatCompletions,
			proto:     protocol.ProtocolOpenAIChatCompletions,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardChatErrorBody(c, http.StatusBadRequest, badReqBody)
			},
		},
		{
			name:      "WriteForwardResponsesFallbackError",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardResponsesFallbackError(c, http.StatusBadGateway, "upstream_error", "fallback failed")
			},
		},
		{
			name:      "WriteForwardPassthroughErrorEnvelope",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardPassthroughErrorEnvelope(c, http.StatusBadGateway, nil, "Upstream request failed", func(*gin.Context, int, []byte) bool { return false })
			},
		},
		{
			name:      "WriteForwardFastPolicyBlocked messages",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusForbidden,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteForwardFastPolicyBlocked(c, "fast tier denied", func(*gin.Context) bool { return false }, func(*gin.Context, int, string, string) {})
			},
		},
		{
			name:      "WriteOpenAIForwardRejection",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				gatewayhttp.WriteOpenAIForwardRejection(c, http.StatusBadRequest, "invalid_request_error", "invalid tool", "tools")
			},
		},
		{
			name:      "OpenAIResponseOutput.ResponseError 400",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				out := &OpenAIResponseOutput{}
				resp := &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(badReqBody))),
				}
				_, _ = out.ResponseError(c.Request.Context(), resp, c, provider, []byte(`{"model":"gpt-5.4"}`), "gpt-5.4")
			},
		},
		{
			name:      "WriteOpenAIUpstreamClientError",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				WriteOpenAIUpstreamClientError(c, http.StatusBadRequest, badReqBody, "bad input")
			},
		},
		{
			name:      "GeminiOutput.GeminiMappedError",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				out := &gatewayhttp.GeminiOutput{GoogleOutput: gatewayhttp.GoogleOutput{Context: c}}
				_ = out.GeminiMappedError(geminiProvider, http.StatusBadRequest, "req-1", []byte(`{"error":{"message":"invalid prompt"}}`))
			},
		},
		{
			name:      "AntigravityOutput.MappedClaudeError",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				out := &gatewayhttp.AntigravityOutput{GoogleOutput: gatewayhttp.GoogleOutput{Context: c}}
				_ = out.MappedClaudeError(antigravityProvider, http.StatusBadRequest, "req-2", []byte(`{"error":{"message":"bad ag input"}}`))
			},
		},
		{
			name:      "AntigravityOutput.MappedAntigravityCompatError",
			path:      gatewayhttp.EndpointChatCompletions,
			proto:     protocol.ProtocolOpenAIChatCompletions,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				out := &gatewayhttp.AntigravityOutput{GoogleOutput: gatewayhttp.GoogleOutput{Context: c}}
				_ = out.MappedAntigravityCompatError(antigravityProvider, http.StatusBadRequest, "req-3", []byte(`{"error":{"message":"bad compat input"}}`))
			},
		},
		{
			name:      "writeTextResponsesError",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				writeTextResponsesError(c, http.StatusBadGateway, "upstream_error", "conversion failed")
			},
		},
		{
			name:      "WriteForwardMessageGenericError",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusInternalServerError,
			emit: func(c *gin.Context) {
				WriteForwardMessageGenericError(c, func() {})
			},
		},
		{
			name:      "AnthropicResponseTooLarge",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				gatewayhttp.AnthropicResponseTooLarge(c)
			},
		},
		{
			name:      "OpenAIResponseTooLarge",
			path:      gatewayhttp.EndpointChatCompletions,
			proto:     protocol.ProtocolOpenAIChatCompletions,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				gatewayhttp.OpenAIResponseTooLarge(c)
			},
		},
		{
			name:      "OpenAIRequests.EnforceClient messages",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusForbidden,
			emit: func(c *gin.Context) {
				codexProvider := &gatewayprovider.ExecutionProvider{
					Record: providercore.Record{
						ID:       4,
						Name:     "codex-only",
						Platform: capability.PlatformOpenAI,
						Type:     capability.ProviderTypeOAuth,
						Extra:    map[string]any{"codex_cli_only": true},
					},
				}
				_ = (&OpenAIRequests{}).EnforceClient(c.Request.Context(), c, codexProvider, nil, egress.TLSFingerprintRouterMatchResult{})
			},
		},
		{
			name:      "openAIMessagesExecutionAdapter.Error",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusForbidden,
			emit: func(c *gin.Context) {
				(&openAIMessagesExecutionAdapter{c: c}).Error(http.StatusForbidden, "forbidden_error", "reasoning limit exceeded")
				require.True(t, gatewayhttp.IsResponseCommitted(c))
			},
		},
		{
			name:      "WriteGrokForwardInvalidRequest responses",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				WriteGrokForwardInvalidRequest(c, "unsupported tool", "tools")
				require.True(t, gatewayhttp.IsResponseCommitted(c))
			},
		},
		{
			name:      "WriteGrokForwardInvalidRequest messages",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				WriteGrokForwardInvalidRequest(c, "unsupported tool", "tools")
				require.True(t, gatewayhttp.IsResponseCommitted(c))
			},
		},
		{
			name:      "OpenAIResponseOutput.ProtocolError",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusBadGateway,
			emit: func(c *gin.Context) {
				resp := &http.Response{Header: http.Header{"Content-Type": []string{"application/json"}}}
				_ = (&OpenAIResponseOutput{}).ProtocolError(resp, c, "malformed upstream payload")
			},
		},
		{
			name:      "CyberHandler.RejectSession anthropic",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: "event: error\n",
			wantCode:  http.StatusForbidden,
			emit: func(c *gin.Context) {
				p := &cyberTestPorts{enabled: true, scope: true, found: "blocked"}
				require.True(t, newCyberTest(p).RejectSession(c, prefaceKey(), nil, "claude-sonnet-4-5", gatewayhttp.CyberBlockAnthropic))
			},
		},
		{
			name:      "CyberHandler.RejectSession responses",
			path:      gatewayhttp.EndpointResponses,
			proto:     protocol.ProtocolOpenAIResponses,
			wantToken: "event: response.failed\n",
			wantCode:  http.StatusForbidden,
			emit: func(c *gin.Context) {
				p := &cyberTestPorts{enabled: true, scope: true, found: "blocked"}
				require.True(t, newCyberTest(p).RejectSession(c, prefaceKey(), nil, "gpt-5.4", gatewayhttp.CyberBlockResponses))
			},
		},
		{
			name:      "UnifiedTextExecutor.prepareNativeMessages parse error",
			path:      gatewayhttp.EndpointMessages,
			proto:     protocol.ProtocolAnthropicMessages,
			wantToken: `data: {"type":"error"`,
			wantCode:  http.StatusBadRequest,
			emit: func(c *gin.Context) {
				_, _, _, err := (&UnifiedTextExecutor{}).prepareNativeMessages(c, provider, []byte("{bad-json"))
				require.Error(t, err)
				require.True(t, gatewayhttp.IsResponseCommitted(c))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			httptestkit.RunStream(t, tc.path, tc.proto, "", true, gatewayhttp.TextRequestTiming(), gatewayhttp.DownstreamSSEKeepalive(10*time.Millisecond, 0), func(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder) {
				require.False(t, gatewayhttp.CommittedSSE(c))
				require.False(t, gatewayhttp.TerminalSSEDelivered(c))
				openResponseDispatch(t, c)
				time.Sleep(15 * time.Millisecond)
				synctest.Wait()
				require.True(t, gatewayhttp.CommittedSSE(c))
				require.False(t, gatewayhttp.TerminalSSEDelivered(c))
				require.Equal(t, -1, gatewayhttp.HeartbeatAdjustedWrittenSize(c))
				require.Positive(t, rec.Body.Len())
				tc.emit(c)

				require.True(t, gatewayhttp.TerminalSSEDelivered(c))
				synctest.Wait()
				bytesAfterTerminal := rec.Body.Len()
				time.Sleep(40 * time.Millisecond)
				synctest.Wait()
				require.Equal(t, bytesAfterTerminal, rec.Body.Len())

				body := rec.Body.String()
				require.Equal(t, http.StatusOK, rec.Code)
				require.Contains(t, body, tc.wantToken)
				httptestkit.AssertSSEBody(t, body)
				streamErr, ok := gatewayhttp.GetOpsStreamError(c)
				require.True(t, ok)
				require.Equal(t, tc.wantCode, streamErr.IntendedStatus)
			})
		})
	}
}

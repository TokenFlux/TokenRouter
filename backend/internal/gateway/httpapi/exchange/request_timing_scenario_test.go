package exchange

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestTextRequestTimingConvertedChat verifies actual Chat readers and
// conversion into each supported client text protocol. Kimi and DeepSeek and
// OpenAI routes share observation after conversion, while usage and terminal
// delivery remain intact.
func TestTextRequestTimingConvertedChat(t *testing.T) {
	payload := "data: {\"id\":\"chat-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\ndata: {\"id\":\"chat-1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
	for _, platform := range []string{capability.PlatformOpenAI, capability.PlatformDeepseek, capability.PlatformKimi, capability.PlatformZhipu, capability.PlatformGrok} {
		for _, ingress := range textAPIKeyProtocolIngressCases() {
			t.Run(platform+"/"+ingress.name, func(t *testing.T) {
				body := strings.ReplaceAll(string(ingress.body), "false", "true")
				if platform == capability.PlatformGrok {
					body = strings.ReplaceAll(body, "deepseek-chat", "grok-4.5")
				}
				source := protocol.ProtocolOpenAIResponses
				if ingress.name == "messages" {
					source = protocol.ProtocolAnthropicMessages
				}
				if ingress.name == "chat completions" {
					source = protocol.ProtocolOpenAIChatCompletions
				}
				target := protocol.ProtocolOpenAIChatCompletions
				provider := adaptiveProtocolTestProvider(platform, nil)
				provider.Record.Credentials = map[string]any{"api_key": "test", "base_url": "http://upstream.example", providercore.UpstreamProtocolsKey: []protocol.ProtocolID{target}}
				group := &routing.Group{ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{source: {target}}}
				router := gin.New()
				router.Use(gatewayhttp.TextRequestTiming())
				var stages *timing.Stages
				router.POST(ingress.path, func(c *gin.Context) {
					ctx := requeststate.WithClientProtocol(requeststate.WithGroup(c.Request.Context(), group), source)
					c.Request = c.Request.WithContext(ctx)
					stages = timing.StagesFromContext(ctx)
					gatewayhttp.SetOpsRequestContext(c, "model", true)
					gatewayhttp.MarkOpsProviderSlotAcquired(c)
					response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(payload))}
					timing.ObserveResponse(timing.BeginHTTPTrace(ctx), response)
					transport := &auxiliaryHTTPRecorder{resp: response}
					svc := newResponsesFixture(responsesFixtureInputs{options: protocolHTTPOptions(), transport: transport})
					var err error
					switch source {
					case protocol.ProtocolAnthropicMessages:
						_, err = svc.Text.Messages(ctx, c, provider, []byte(body), "", "")
					case protocol.ProtocolOpenAIChatCompletions:
						_, err = svc.Text.Chat(ctx, c, provider, []byte(body), "", "")
					default:
						_, err = svc.Forward(ctx, c, provider, []byte(body))
					}
					require.NoError(t, err)
				})
				output := httptest.NewRecorder()
				router.ServeHTTP(output, httptest.NewRequest(http.MethodPost, ingress.path, strings.NewReader(body)))
				require.Contains(t, output.Body.String(), "hello")
				for _, key := range []string{"upstream_first_event_ms", "first_visible_output_ms", "first_downstream_flush_ms"} {
					require.Contains(t, stages.Snapshot(), key)
				}
			})
		}
	}
}

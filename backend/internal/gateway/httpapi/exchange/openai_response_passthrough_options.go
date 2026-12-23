package exchange

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaytelemetry "github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_passthrough_options.go configures passthrough readers with
// HTTP headers, keepalives and terminal-error callbacks.
// Passthrough readers retain Responses framing while sharing HTTP health and
// terminal-error decisions with ordinary output. Their stream bindings carry
// the current provider and request observations, and their nonstream binding
// changes the terminal failover observation to identify the passthrough path.
//
// Keepalive startup copies the reader's prepared header values onto the live
// HTTP writer before a heartbeat can commit them. The returned stop callback
// belongs to the reader's lifetime. Passthrough header relay includes quota
// and turn-state policy, while model observation uses the request observer
// established during attempt preparation. These choices keep timeout and error
// handling attached to the response whose bytes the client receives.

// PassthroughOptions binds passthrough stream and buffered readers to the
// current HTTP attempt. Callers establish model observation during attempt
// preparation and retain c, provider and dependencies until reading completes.
// The reader owns its returned heartbeat-stop callback, while the execution
// caller closes the response body.
//
// Startup copies prepared header slices before starting a configured
// heartbeat, so the writer commits the reader's current metadata. Nonstream
// terminal classification uses passthrough observations, and stream error
// callbacks preserve that path marker for Ops. Model, missing-usage and
// missing-terminal observations remain separate from the entry's completion
// decision.
func (p *OpenAIResponseOutput) PassthroughOptions(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider) upstreamopenai.PassthroughOptions {
	stream := p.sharedStreamOptions(ctx, c, provider, true)
	nonstream := p.NonStreamOptions(ctx, c, provider)
	nonstream.FailedTerminal = func(resp *http.Response, event string, body []byte, message, model string) error {
		return p.failedResponseTerminal(ctx, c, provider, resp, event, body, message, model, true)
	}
	return upstreamopenai.PassthroughOptions{
		ObserveModel: func(body []byte, event string) {
			gatewayhttp.UpstreamResponseModelObserverFromContext(c).ObserveOpenAIModel(body, event)
		},
		StreamOptions: stream,
		NonStream:     nonstream,
		Headers: func(dst, src http.Header) {
			WriteOpenAIPassthroughResponseHeaders(dst, src, p.Headers)
		},
		MissingUsage: func(resp *http.Response, usage *openai.ForwardUsage, event string, disconnected bool) {
			if resp == nil {
				return
			}
			var id int64
			if provider != nil {
				id = provider.Record.ID
			}
			gatewaytelemetry.SuccessMissingUsage(ctx, id, resp.StatusCode, usage, event, disconnected)
		},
		MissingTerminal: func(id string) {
			logging.FromContext(ctx).With(zap.String("component", "service.openai_gateway"), zap.Int64("provider_id", provider.Record.ID), zap.String("upstream_request_id", id)).Info("OpenAI passthrough upstream stream ended without [DONE], possible interrupted stream")
		},
	}
}

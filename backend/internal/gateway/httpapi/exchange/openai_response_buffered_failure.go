package exchange

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_response_buffered_failure.go handles failed Responses terminals before
// Chat or Messages JSON conversion. The terminal supplies failure evidence
// inside a successful HTTP transport response, so provider health and final
// presentation derive their statuses from that evidence. Cyber rejection keeps
// observed usage with its moderation mark and ends processing before provider
// health or administrator presentation rules run.
//
// Health can select a generic rejection or provider failover. Failover passes
// applied effects directly to the error builder, preventing another health
// update for the same failure. Remaining failures record Ops before matching
// presentation rules. The supplied protocol writer controls its usual response
// commitment, while a matching rule marks commitment before either writer runs.

// bufferedResponseFailure handles one failed terminal before buffered output
// and returns the failure for the attempt loop. Callers supply the protocol
// writer and its default error type, and keep the request, provider and response
// available throughout this synchronous operation.
//
// Cyber evidence and health decisions precede final presentation. A failover
// result carries the already-applied health effects and leaves client output
// unwritten. Final rule matches mark commitment before writing; other final
// branches rely on the supplied writer's commitment behavior.
func (p *OpenAIResponseOutput) bufferedResponseFailure(
	c *gin.Context,
	provider *gatewayprovider.ExecutionProvider,
	resp *http.Response,
	requestID, upstreamModel string,
	finalResponse *wire.ResponsesResponse,
	usage wire.ForwardUsage,
	defaultErrorType string,
	writeError func(*gin.Context, int, string, string),
) error {
	// Classification continues if event marshaling fails; the message still comes
	// from finalResponse, while byte-based cyber detection and rules receive no payload.
	payload, _ := json.Marshal(map[string]any{"type": "response.failed", "response": finalResponse})
	if hit, code, msg := openai.DetectOpenAICyberPolicy(payload); hit {
		// Buffered cyber rejection precedes converted client content. Attach observed
		// usage to its moderation mark before the protocol writer publishes the error.
		// Retained moderation evidence is capped at 4096 UTF-8-safe bytes.
		gatewayhttp.MarkOpsCyberPolicy(c, moderationflow.Mark{
			Code:           code,
			Message:        msg,
			Body:           logredact.TruncateUTF8(string(payload), 4096),
			UpstreamStatus: http.StatusOK,
			UpstreamInTok:  usage.InputTokens,
			UpstreamOutTok: usage.OutputTokens,
		})
		clientMsg := msg
		if clientMsg == "" {
			clientMsg = "Request blocked by upstream cyber-security policy"
		}
		writeError(c, http.StatusBadRequest, "invalid_request_error", clientMsg)
		return fmt.Errorf("openai cyber_policy: %s", msg)
	}
	message := openAICompatFailedResponseMessage(finalResponse)
	evidence, decision := p.ApplyStreamFailurePolicy(
		c.Request.Context(), provider, upstreamModel, resp.Header, payload, message,
	)
	policyStatus := evidence.Status
	if decision.ShouldReturnGenericError() {
		writeError(c, http.StatusInternalServerError, "api_error", "Upstream gateway error")
		return fmt.Errorf("upstream response failed: status=%d (not in custom error codes)", policyStatus)
	}
	// Health policy can request another provider before buffered JSON is written;
	// passing the applied effects lets the builder reuse that health decision directly.
	if decision.ShouldFailover(health.ExecutionErrorPolicy(provider), policyStatus, evidence.ShouldFailover(false)) {
		return p.NewStreamPolicyFailureWithModel(
			c, provider, false, requestID, resp.Header, payload, message,
			&AppliedOpenAIResponseEffects{Failure: evidence, StatusCode: policyStatus, StopScheduling: decision.StopScheduling}, upstreamModel,
		)
	}
	message = p.RecordStreamError(c, provider, false, requestID, "http_error", evidence)
	out, matched := resolveConvertedFailure(c, provider.Record.Platform, policyStatus, payload, message, defaultErrorType)
	writeError(c, out.Status, out.Type, out.Message)
	if matched {
		return fmt.Errorf("upstream response failed (passthrough): %s", out.Message)
	}
	return fmt.Errorf("upstream response failed: %s", message)
}

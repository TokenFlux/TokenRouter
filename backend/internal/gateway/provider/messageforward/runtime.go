package messageforward

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// runtime.go starts native Messages, token counting, and converted OpenAI
// flows with fresh attempt state. Each native Messages entry creates its own
// preparation state before invoking gateway/conversation, Converted executes OpenAI
// Chat or Responses requests across Anthropic, Vertex, and Bedrock targets, and
// Count uses its retained HTTP response to finish telemetry without a usage writer.

// Execute forwards one parsed Messages request using fresh attempt state for
// the selected provider. gateway/conversation controls preparation and partial
// results; the outer gateway selects any replacement provider.
// @project-doc docs/architecture/gateway_request_lifecycle.md#protocol_conversion_boundary
func (r *Runtime) Execute(ctx context.Context, output HTTPBoundary, target *gatewayadapter.ExecutionProvider, parsed *requeststate.ParsedRequest) (*gatewayexecution.NativeResult, error) {
	var preStripEffort *string
	if parsed != nil && gatewayadapter.ExecutionModelPolicy(target).ShouldStripWireEffort(ctx, parsed.Model) {
		preStripEffort = protocol.NormalizeClaudeOutputEffort(parsed.OutputEffort)
	}
	adapter := newAttemptWithContext(ctx, r, output, target)
	adapter.state.APIKeyID = parsedAPIKeyID(parsed)
	result, err := conversation.Messages(ctx, adapter, adapter.input(), parsed)
	out := result
	// Preserve pre-strip Claude effort for usage recording when wire effort
	// stripping cleared output_config.effort on the adopted outbound payload.
	if out != nil && out.ReasoningEffort == nil && preStripEffort != nil {
		out.ReasoningEffort = preStripEffort
	}
	return out, err
}

// Count runs token counting with fresh preparation state for the selected
// provider. The counting flow owns its response format and reports unsupported
// routes separately from ordinary generation errors. The latest retained HTTP
// response identifies the final dispatch after signature repair; prior HTTP
// failures and failed sends keep their already observed outcomes.
func (r *Runtime) Count(ctx context.Context, output HTTPBoundary, target *gatewayadapter.ExecutionProvider, parsed *requeststate.ParsedRequest) (failure error) {
	adapter := &countAttempt{attempt: newAttempt(r, output, target)}
	adapter.state.APIKeyID = parsedAPIKeyID(parsed)
	defer func() {
		telemetry.ObserveRequestResult(ctx, telemetry.RequestAttemptFromResponse(adapter.response), failure)
	}()
	return conversation.CountTokens(ctx, adapter, adapter.input(), parsed)
}

// Converted executes one IR-based OpenAI Chat, OpenAI Responses, or Gemini
// GenerateContent conversion attempt across Anthropic, Vertex, or AWS Bedrock
// targets via conversation.AsConverted. Out-of-band client model, group-mapped
// model, and stream hints stored on ctx populate ConversionInput for URL-routed
// Gemini requests, while returned partial observations remain paired with any error.
func (r *Runtime) Converted(ctx context.Context, output HTTPBoundary, target *gatewayadapter.ExecutionProvider, source protocol.ProtocolID, body []byte) (*gatewayexecution.NativeResult, error) {
	if r != nil && r.dependencies.Enter != nil {
		done, err := r.dependencies.Enter()
		if err != nil {
			return nil, err
		}
		if done != nil {
			defer done()
		}
	}
	clientModel := requeststate.ClientModelFromContext(ctx)
	mappedModel := requeststate.MappedModelFromContext(ctx)
	var clientStream *bool
	if streamVal, ok := requeststate.ClientStreamFromContext(ctx); ok {
		clientStream = &streamVal
	}
	adapter := &convertedAttempt{
		s:              r,
		c:              output,
		provider:       target,
		source:         source,
		requestBodyLen: len(body),
		state:          &AttemptState{PrepareStartedAt: time.Now()},
		originalModel:  clientModel,
	}
	in := conversation.ConversionInput{
		OAuth:        target != nil && target.View().IsOAuth(),
		Bedrock:      target != nil && target.View().IsBedrock(),
		ClientModel:  clientModel,
		MappedModel:  mappedModel,
		ClientStream: clientStream,
	}
	return conversation.AsConverted(ctx, source, adapter, in, body)
}

// parsedAPIKeyID extracts the authenticated API Key identifier from parsed
// session context, returning zero when session metadata is absent.
func parsedAPIKeyID(parsed *requeststate.ParsedRequest) int64 {
	if parsed == nil || parsed.SessionContext == nil {
		return 0
	}
	return parsed.SessionContext.APIKeyID
}

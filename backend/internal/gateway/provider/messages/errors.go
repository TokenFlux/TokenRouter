package messages

import (
	"context"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewayhealth "github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// errors.go connects Anthropic error presentation with retained response bytes
// and provider health decisions.
// An upstream error body is inspected by health policy and HTTP presentation
// during the same attempt. The adapter retains captured bytes and can rebuild
// the response reader so later consumers see the diagnostic evidence after the
// network reader has been consumed.
//
// Retry exhaustion first applies explicit provider policy, including custom
// error code and pool decisions. Default persisted handling is then limited to
// OAuth status 403 on that path; ordinary failover health uses the first
// requested model. These decisions are passed to gateway/conversation, where error
// rules and response commitment determine the final client presentation.

// errorExchange binds upstream failure evidence to provider health and HTTP
// presentation.
type errorExchange struct {
	// runtime, output, state, and target are borrowed during synchronous
	// error handling. response supplies the current headers and body;
	// ReadBody saves captured bytes in body for subsequent health
	// inspection.
	runtime *Runtime      // shared Messages forwarding runtime
	output  HTTPBoundary  // current HTTP error presenter
	state   *AttemptState // current attempt diagnostic state
	// selected execution provider state
	target   *gatewayadapter.ExecutionProvider
	response *http.Response // current upstream failure response
	body     []byte         // captured error response bytes
}

// handleError applies Messages error handling for
// the retained response. It supplies provider identity, response status,
// request ID, and requested models; caller ownership includes closing any
// rebuilt body.
func (r *Runtime) handleError(ctx context.Context, output HTTPBoundary, state *AttemptState, target *gatewayadapter.ExecutionProvider, response *http.Response, models ...string) (*gatewayexecution.NativeResult, error) {
	ports := &errorExchange{runtime: r, output: output, state: state, target: target, response: response}
	input := conversation.ErrorInput{
		ProviderID: target.Record.ID, ProviderName: target.Record.Name, ProviderType: target.Record.Type,
		Platform: target.Record.Platform, RequestID: response.Header.Get("x-request-id"), Status: response.StatusCode,
		RequestedModels: models, LogBody: r.options.LogErrorBody, LogBodyMaxBytes: r.options.LogErrorBodyMaxBytes,
	}
	return conversation.AnthropicError(ctx, ports, input)
}

// ScheduleActivity delegates eligible provider activity scheduling before final
// error handling.
func (e *errorExchange) ScheduleActivity() { e.runtime.scheduleActivity(e.target) }

// ReadBody stores bounded diagnostic bytes and returns the source read error.
// The response remains caller-owned, and later health observation uses the
// saved bytes even when reading reports an error.
func (e *errorExchange) ReadBody() ([]byte, error) {
	body, err := e.runtime.readErrorBody(e.response)
	e.body = body
	return body, err
}

// Health applies the target provider policy and optional default health
// observation. Persisted default observation receives the first requested
// model, while the result supplies the presentation flow generic and retry
// choices.
func (e *errorExchange) Health(ctx context.Context, status int, models []string) failover.ErrorDecision {
	decision := provider.ErrorDecisionWithoutPersistence(gatewayadapter.ExecutionErrorPolicy(e.target), status)
	if e.runtime.dependencies.Health != nil {
		if len(models) > 0 {
			// Scope this default observation to the first requested
			// model.
			models = models[:1]
		} else {
			models = nil
		}
		decision = gatewayadapter.ApplyExecutionHealth(ctx, e.runtime.dependencies.Health, e.target, gatewayhealth.FromContext(ctx, status, e.response.Header, e.body, models))
	}
	return e.decision(decision, status)
}

// decision translates a provider health result into generic, failover, and
// retry choices.
func (e *errorExchange) decision(decision provider.UpstreamErrorDecision, status int) failover.ErrorDecision {
	policy := gatewayadapter.ExecutionErrorPolicy(e.target)
	return failover.ErrorDecision{Generic: decision.ShouldReturnGenericError(), Failover: decision.ShouldFailover(policy, status, false), RetrySameProvider: decision.RetryableOnSameProvider(policy, status)}
}

// Failover constructs the failure signal for the outer provider loop. It
// retains the supplied diagnostic bytes, and retry carries same-provider replay
// permission selected by the error handling flow.
func (e *errorExchange) Failover(status int, body []byte, retry bool) error {
	return &failover.UpstreamFailoverError{StatusCode: status, ResponseHeaders: e.response.Header.Clone(), ResponseBody: body, RetryableOnSameProvider: retry}
}

// Commit records semantic response commitment through the current HTTP
// presentation adapter.
func (e *errorExchange) Commit() { e.output.Commit() }

// Message delegates the selected Anthropic error envelope to current HTTP
// presentation.
func (e *errorExchange) Message(status int, kind, message string) {
	e.output.MessageError(status, kind, message)
}

// Raw delegates the selected JSON error bytes to current HTTP presentation.
func (e *errorExchange) Raw(status int, body []byte) { e.output.RawError(status, body) }

// MatchRule delegates presentation rule matching for platform, status, and
// error bytes.
func (e *errorExchange) MatchRule(platform string, status int, body []byte) *errorpolicy.ErrorPassthroughRule {
	return e.output.MatchRule(platform, status, body)
}

// ApplyRuleObservation forwards matched passthrough rule monitoring and SLA
// flags to the current HTTP output boundary.
func (e *errorExchange) ApplyRuleObservation(rule *errorpolicy.ErrorPassthroughRule) {
	e.output.ApplyRuleObservation(rule)
}

// ScopeDiagnostic logs saved mimic evidence for recognized Claude Code
// authorization errors. Logging requires a present HTTP context and nonblank
// MimicDebug retained by this attempt preparation.
func (e *errorExchange) ScopeDiagnostic(message string, status int, requestID string) {
	if claudeScopeError(message) && e.output.Present() && strings.TrimSpace(e.state.MimicDebug) != "" {
		logging.LegacyPrintf("service.gateway", "[ClaudeMimicDebugOnError] status=%d request_id=%s %s", status, requestID, e.state.MimicDebug)
	}
}

// SetError records upstream failure status and details for current request
// diagnostics.
func (e *errorExchange) SetError(status int, message, detail string) {
	e.output.SetError(status, message, detail)
}

// Observe appends the failure fields used by this error adapter to HTTP
// diagnostics.
func (e *errorExchange) Observe(notice conversation.Notice) {
	e.output.Observe(conversation.Notice{
		Platform: notice.Platform, ProviderID: notice.ProviderID,
		UpstreamStatusCode: notice.UpstreamStatusCode, UpstreamRequestID: notice.UpstreamRequestID,
		Kind: notice.Kind, Message: notice.Message, Detail: notice.Detail,
	})
}

// Log writes the supplied error diagnostic under the gateway logging component.
func (*errorExchange) Log(message string) { logging.LegacyPrintf("service.gateway", "%s", message) }

// Truncate delegates a UTF-8 diagnostic prefix using the supplied byte limit.
func (*errorExchange) Truncate(value string, limit int) string {
	return logredact.TruncateUTF8(value, limit)
}

// TruncateBytes delegates bounded one-line diagnostics for the supplied
// response body bytes.
func (*errorExchange) TruncateBytes(body []byte, limit int) string {
	return logredact.TruncateLine(body, limit)
}

// Sanitize removes sensitive upstream query values from supplied error
// diagnostic text.
func (*errorExchange) Sanitize(value string) string { return logredact.SanitizeUpstreamQueries(value) }

// failoverHealth applies default health observation to the first requested
// model after capturing error bytes. Missing Health returns the provider policy
// decision; callers own the response reader after inspection.
func (r *Runtime) failoverHealth(ctx context.Context, response *http.Response, target *gatewayadapter.ExecutionProvider, models ...string) provider.UpstreamErrorDecision {
	// Keep the diagnostic prefix available after read failures because
	// policy evaluation still uses that evidence to classify the last
	// upstream response.
	body, _ := r.readErrorBody(response)
	if r.dependencies.Health == nil {
		return provider.ErrorDecisionWithoutPersistence(gatewayadapter.ExecutionErrorPolicy(target), response.StatusCode)
	}
	if len(models) > 0 {
		// Scope this default observation to the first requested model.
		models = models[:1]
	} else {
		models = nil
	}
	return gatewayadapter.ApplyExecutionHealth(ctx, r.dependencies.Health, target, gatewayhealth.FromContext(ctx, response.StatusCode, response.Header, body, models))
}

// claudeScopeError recognizes both Claude Code authorization phrases in
// normalized error text.
func claudeScopeError(message string) bool {
	message = strings.ToLower(strings.TrimSpace(message))
	return message != "" && strings.Contains(message, "only authorized for use with claude code") &&
		strings.Contains(message, "cannot be used for other api requests")
}

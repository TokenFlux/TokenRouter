package provider

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// grok_failure_policy.go classifies Grok failover and same-provider retry
// eligibility from response evidence.
// Grok response failures separate request-content refusal, temporary model
// capacity, exhausted quota, and provider endpoint compatibility.
// Same-provider retries use platform classification before pool defaults, with
// a single explicit retry cap for capacity. Idle-stream errors carry replay
// eligibility separately from provider-health scope so the caller can budget
// recovery after empty output.
//
// Custom handled error codes prevent same-provider retry before capacity and
// pool rules are considered. A capacity rejection with status 429 permits a
// bounded retry even outside the pool rule, while billing, Free usage, and
// compatibility failures do not. Retry metadata carries its delay and deadline
// separately so the outer provider loop can apply its request budget.

// GrokContentPolicyClientMessage extracts and sanitizes upstream text before
// applying Grok content-refusal wording.
func GrokContentPolicyClientMessage(responseBody []byte) string {
	return grok.GrokContentPolicyClientMessage(logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(responseBody))))
}

// ShouldFailoverGrokResponse classifies response eligibility for another
// provider from status and body. Content-policy refusals stay on the current
// request; decoder compatibility, method rejection, and selected Grok failure
// classes permit their specific failover decisions.
func ShouldFailoverGrokResponse(statusCode int, responseBody []byte) bool {
	return grokShouldSwitch(statusCode, responseBody, grok.ClassifyGrokUpstreamFailure(statusCode, responseBody, ""))
}

func grokShouldSwitch(statusCode int, responseBody []byte, decision grok.GrokUpstreamFailureDecision) bool {
	if grok.IsGrokContentPolicyRejection(statusCode, responseBody) {
		return false
	}
	// Decoder rejection identifies a wire compatibility issue for this endpoint;
	// another compatible target can use a different decoder for the same request.
	if grok.IsGrokDecoderCompatibilityError(statusCode, responseBody) {
		return true
	}
	// Some xAI-compatible endpoints use 405 for unsupported interfaces.
	// Another provider may support the interface, so permit failover.
	if statusCode == http.StatusMethodNotAllowed {
		return true
	}
	switch decision.Class {
	case grok.GrokFailureFreeUsage, grok.GrokFailureEmptyUpstream, grok.GrokFailureBilling, grok.GrokFailureModelCapacity, grok.GrokFailureCompatibility:
		return decision.ShouldFailover
	}
	return ShouldFailoverUpstreamStatus(statusCode)
}

// GrokFailure returns the single recovery decision for native, converted and
// media endpoints. Nil leaves terminal presentation to the current protocol.
// Health may veto reuse. Pool eligibility can never undo a quota or billing denial.
func GrokFailure(target *ExecutionProvider, status int, headers http.Header, body []byte, health providercore.UpstreamErrorDecision) *forwardcore.UpstreamFailoverError {
	if target == nil || !target.View().IsGrok() || health.ShouldReturnGenericError() || grok.IsGrokContentPolicyRejection(status, body) {
		return nil
	}
	evidence := grok.ClassifyGrokUpstreamFailure(status, body, "")
	if !health.ShouldFailover(ExecutionErrorPolicy(target), status, grokShouldSwitch(status, body, evidence)) {
		return nil
	}
	return grokProviderFailure(target, status, headers, body, health, evidence)
}

// grokProviderFailure also serves auxiliary paths whose protocol has already
// determined that switching is possible. Reuse remains subject to all vetoes.
func grokProviderFailure(target *ExecutionProvider, status int, headers http.Header, body []byte, health providercore.UpstreamErrorDecision, evidence grok.GrokUpstreamFailureDecision) *forwardcore.UpstreamFailoverError {
	f := &forwardcore.UpstreamFailoverError{Platform: target.Record.Platform, StatusCode: status, ResponseHeaders: headers.Clone(), ResponseBody: body}
	if evidence.QuotaExhausted() || evidence.Class == grok.GrokFailureCompatibility || health.BlocksReuse() {
		f.ProviderBlocked = true
		return f
	}
	pool := target.View().IsPoolMode()
	if pool && !target.View().IsPoolModeRetryableStatus(status) {
		return f
	}
	if status == http.StatusTooManyRequests && evidence.Class == grok.GrokFailureModelCapacity {
		f.RetryableOnSameProvider = true
		f.SameProviderRetryDelay = 500 * time.Millisecond
		f.SameProviderRetryDeadline = time.Now().Add(30 * time.Second)
		f.SameProviderRetryMax = 1
	} else {
		f.RetryableOnSameProvider = pool
	}
	f.RequestScopedTransient = f.RetryableOnSameProvider && status == http.StatusTooManyRequests
	return f
}

// GrokStreamIdleFailure constructs an empty-upstream failover error for a
// stream with no data. Grok platform targets allow one same-provider replay
// before a deadline measured by idle from now; the handler also enforces its
// request-wide budget.
func GrokStreamIdleFailure(provider *ExecutionProvider, idle time.Duration) *forwardcore.UpstreamFailoverError {
	msg := fmt.Sprintf("Grok stream idle timeout after %s with no upstream data", idle.Round(time.Second))
	return &forwardcore.UpstreamFailoverError{
		StatusCode:               502,
		ResponseBody:             []byte(`{"error":{"code":"empty_upstream","message":"` + strings.ReplaceAll(msg, `"`, `'`) + `"}}`),
		SafeToFailoverAfterWrite: true,
		// Grok platform targets permit one bounded replay for this empty-stream
		// observation; the request owner retains its separate retry and provider-switch limits.
		RetryableOnSameProvider: provider != nil && provider.Record.Platform == capability.PlatformGrok,
		RequestScopedTransient:  true,
		SameProviderRetryMax:    1,
		// The deadline starts at failure observation using idle as its allowance.
		// Eligibility after that deadline is decided by the caller's provider loop.
		SameProviderRetryDeadline: time.Now().Add(idle),
	}
}

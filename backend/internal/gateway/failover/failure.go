package failover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// failure.go carries classified upstream failures and translates their retry
// instructions for the failover state. Provider failover combines the upstream
// outcome with retry instructions and the caller's remaining attempt and output
// window. An explicit stop action ends provider switching, while the zero
// action keeps legacy retry permission. Credential failures additionally name
// their scope so a shared configuration problem can stop switching without
// being classified as one provider's inference failure.
//
// RetryFailure transfers budget-relevant values to the request's failover
// state, leaving display overrides and post-write output eligibility with their
// HTTP callers. Same-provider delays, deadlines, and count caps interact in that
// state. Time windows can only narrow the ordinary pool allowance. Scheduling feedback and API-key health classification
// have separate gates, so request-transient metadata alone does not change
// ShouldReportProviderScheduleFailure's stage-and-scope decision.

// Provider actions govern whether callers may continue selection after the
// current failed attempt, independently of their output and retry-budget limits.
const (
	NextProviderLegacyRetry NextProviderAction = iota // legacy provider-switch permission
	NextProviderRetry                                 // explicit provider-switch permission
	NextProviderStop                                  // stop further provider switching

	// Client messages and stable reasons identify gateway and credential failures
	// for protocol output, request diagnostics, and provider-recovery decisions.
	OpenAIRequestBodyTooLargeClientMessage     = "Request payload is too large"
	OpenAIUpstreamAccessStateReason            = GatewayFailureReason("openai_upstream_access_state")
	OpenAIHTTPContinuationUnsupportedReason    = GatewayFailureReason("openai_http_continuation_unsupported")
	AntigravityCredentialRejectedClientMessage = "Antigravity rejected the OAuth credential after refresh; reauthorize the provider and verify project_id"
	AntigravityCredentialRejectedReason        = GatewayFailureReason("antigravity_oauth_credential_rejected")

	// Silent-refusal values share one identifying code while retaining separate
	// upstream diagnostic and exhausted-failover messages for their respective consumers.
	openAISilentRefusalErrorCode       = "openai_silent_refusal"
	openAISilentRefusalUpstreamMessage = "OpenAI upstream returned an empty completion stream with finish_reason=stop and no usage"
	openAISilentRefusalClientMessage   = "Upstream returned an empty completion without usage; no fallback provider was available"

	// Failure stages distinguish execution outcomes from credential acquisition
	// when callers choose formatting, switching, and provider-feedback behavior.
	ProviderPreparationFailed       GatewayFailureReason = "provider_preparation_failed"
	GatewayFailureStageInference    GatewayFailureStage  = "inference"     // upstream inference failure
	GatewayFailureStageProviderAuth GatewayFailureStage  = "provider_auth" // credential acquisition failure

	// Failure scopes identify the affected resource so credential failures can
	// be reported against a provider or handled as shared/request conditions.
	GatewayFailureScopeProvider GatewayFailureScope = "provider" // selected provider failure
	GatewayFailureScopeShared   GatewayFailureScope = "shared"   // shared configuration/state failure
	GatewayFailureScopeRequest  GatewayFailureScope = "request"  // request-specific failure condition
)

// AgentIdentityTaskRecoveredError signals that an identity task recovered and the caller may retry.
type AgentIdentityTaskRecoveredError struct{}

// NonProviderFaultError marks a local client or policy rejection that must not
// penalize a selected provider's scheduling health statistics.
type NonProviderFaultError interface {
	error
	// IsNonProviderFault reports whether this error represents a caller or
	// local policy condition rather than an upstream provider fault.
	IsNonProviderFault() bool
}

// GatewayFailureStage identifies the failure stage; an empty stage follows inference handling.
type GatewayFailureStage string

// GatewayFailureScope distinguishes provider, shared-credential, and request failures for failover decisions.
type GatewayFailureScope string

// NextProviderAction controls provider switching; the zero value permits retry and NextProviderStop ends switching.
type NextProviderAction uint8

// GatewayFailureReason is the stable diagnostic label attached to a forwarding failure.
type GatewayFailureReason string

// UpstreamFailoverError carries an upstream or credential failure that may trigger provider switching.
// The caller combines its action with response status and remaining retry budget.
type UpstreamFailoverError struct {
	Platform   string // selected upstream provider platform
	StatusCode int    // classified upstream HTTP status
	// ResponseBody and ResponseHeaders carry captured failure evidence for
	// classification and output. Assigning this error shares body, map, and header
	// slice storage; constructors determine whether that evidence was cloned first.
	ResponseBody    []byte              // captured upstream error body
	ResponseHeaders map[string][]string // captured upstream response headers
	// RetryableOnSameProvider permits retries before provider switching. Actual
	// eligibility still depends on the caller's count cap and the supplied deadline.
	RetryableOnSameProvider bool
	ProviderBlocked         bool // quota, cooldown or policy forbids any reuse of this provider
	// SameProviderRetryDelay, SameProviderRetryDeadline, and SameProviderRetryMax
	// are interpreted together by failover state. A positive delay overrides
	// backoff. Deadlines only narrow the ordinary count allowance. A positive cap requires a positive caller count limit
	// and uses the smaller of those two limits.
	SameProviderRetryDelay    time.Duration // requested same-provider wait duration
	SameProviderRetryDeadline time.Time     // same-provider retry window deadline
	SameProviderRetryMax      int           // error-specific retry count cap
	// RequestScopedTransient identifies provider-independent transient capacity.
	// Failover uses its capped backoff, and API-key health classification and
	// retry cooldown exclude it; scheduling feedback applies its own stage/scope rule.
	RequestScopedTransient bool
	// SafeToFailoverAfterWrite supplies the caller's post-write recovery evidence.
	// Output adapters still decide whether actual writes leave the request replayable.
	SafeToFailoverAfterWrite bool
	Stage                    GatewayFailureStage  // inference or credential stage
	Scope                    GatewayFailureScope  // affected failure resource scope
	Reason                   GatewayFailureReason // stable failure diagnostic label
	NextProviderAction       NextProviderAction   // provider-switch permission or stop
	// ClientStatusCode and ClientMessage supply optional final-output overrides.
	// They remain outside RetryFailure, because HTTP error writers decide when
	// an exhausted request uses these display values.
	ClientStatusCode int    // optional client HTTP status
	ClientMessage    string // optional client error message
}

// ErrorDecision holds provider policy choices consumed before client error display.
type ErrorDecision struct {
	// Generic selects the generic envelope before recovery in conversion/count
	// handling; Failover permits recovery, and RetrySameProvider accompanies its
	// signal. Status-qualified Messages HTTP paths use their own failover predicate.
	Generic, Failover, RetrySameProvider bool // generic error selection; provider failover permission; same-provider retry permission
}

// Error returns the fixed marker text identifying a recovered agent-identity task.
func (e *AgentIdentityTaskRecoveredError) Error() string { return "agent identity task recovered" }

// OpenAISilentRefusalErrorBody builds the gateway JSON error payload for an
// empty completion without usage. Encoding failure returns a literal envelope
// carrying the same silent-refusal code, so callers receive a classifiable body
// through either path.
func OpenAISilentRefusalErrorBody() []byte {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    "upstream_error",
			"code":    openAISilentRefusalErrorCode,
			"message": openAISilentRefusalUpstreamMessage,
		},
	})
	if err != nil {
		// The envelope uses string values, and its literal backup retains the
		// same identifying code if encoding fails. Error classifiers can therefore
		// recognize the helper's result through either construction path.
		return []byte(`{"error":{"type":"upstream_error","code":"openai_silent_refusal","message":"OpenAI upstream returned an empty completion stream with finish_reason=stop and no usage"}}`)
	}
	return body
}

// IsOpenAISilentRefusalErrorBody matches the trimmed error.code against the
// gateway's silent-refusal marker. It uses GJSON path extraction without full
// JSON validation; callers needing a decoded payload apply their own parser.
func IsOpenAISilentRefusalErrorBody(body []byte) bool {
	return strings.TrimSpace(gjson.GetBytes(body, "error.code").String()) == openAISilentRefusalErrorCode
}

// OpenAISilentRefusalClientMessage returns the message for silent refusal after failover is exhausted.
func OpenAISilentRefusalClientMessage() string {
	return openAISilentRefusalClientMessage
}

// Error formats this failure's credential reason or upstream HTTP status.
// Call it on a nonnil error; credential-stage values use the reason label,
// while other stages use StatusCode in the diagnostic string.
func (e *UpstreamFailoverError) Error() string {
	if e != nil && e.Stage == GatewayFailureStageProviderAuth {
		return fmt.Sprintf("credential failure: %s (failover)", e.Reason)
	}
	return fmt.Sprintf("upstream error: %d (failover)", e.StatusCode)
}

// ShouldRetryNextProvider reports whether switching is permitted by this error.
// A nil error or explicit NextProviderStop returns false; zero and retry actions
// permit switching, subject to the caller's remaining output and attempt budget.
func (e *UpstreamFailoverError) ShouldRetryNextProvider() bool {
	return e != nil && e.NextProviderAction != NextProviderStop
}

// IsCredentialFailure reports whether the exact provider-auth stage is set.
// Nil errors, empty stages, and all other stage strings return false, following
// inference-style handling at callers that branch on this predicate.
func (e *UpstreamFailoverError) IsCredentialFailure() bool {
	return e != nil && e.Stage == GatewayFailureStageProviderAuth
}

// ShouldReportProviderScheduleFailure permits inference feedback and
// provider-scoped credential feedback, returning false for a nil error.
// Shared and request-scoped credential failures are excluded because this
// predicate attributes credential feedback to the selected provider.
//
// For noncredential stages it returns true regardless of Scope or
// RequestScopedTransient. API-key health and temporary cooldown apply separate
// eligibility checks, including that transient flag, so callers keep those
// decisions separate from scheduling feedback. A request-transient inference
// failure therefore remains reportable through this predicate itself.
func (e *UpstreamFailoverError) ShouldReportProviderScheduleFailure() bool {
	if e == nil {
		return false
	}
	return !e.IsCredentialFailure() || e.Scope == GatewayFailureScopeProvider
}

// RetryFailure creates the retry-budget view consumed by request failover state.
// A nil receiver returns nil. The new value copies scalar retry instructions
// and leaves captured response data and client-output overrides on the error.
func (e *UpstreamFailoverError) RetryFailure() *FailureInfo {
	if e == nil {
		return nil
	}
	delay := e.SameProviderRetryDelay
	now := time.Now()
	if reset := upstream.RetryAfterResetTime(e.ResponseHeaders, now); reset != nil {
		delay = max(delay, reset.Sub(now))
	}
	blocked := e.ProviderBlocked || e.IsCredentialFailure()
	return &FailureInfo{
		StatusCode:                e.StatusCode,
		ProviderBlocked:           blocked,
		RetryableOnSameProvider:   !blocked && e.ShouldRetryNextProvider() && e.RetryableOnSameProvider,
		RequestScopedTransient:    e.RequestScopedTransient,
		SameProviderRetryDelay:    delay,
		SameProviderRetryDeadline: e.SameProviderRetryDeadline,
		SameProviderRetryMax:      e.SameProviderRetryMax,
		RetryNext:                 e.ShouldRetryNextProvider(),
	}
}

// ProviderPlatform returns the upstream provider identity retained by this failure.
// Legacy failures without identity use the supplied protocol default. Callers
// constructing provider failures should populate Platform before exposing exhausted output.
func (e *UpstreamFailoverError) ProviderPlatform(defaultPlatform string) string {
	if e != nil && e.Platform != "" {
		return e.Platform
	}
	return defaultPlatform
}

// ProviderPreparationFailure contains no credential material. Even an
// administrator passthrough rule must not expose token or URL diagnostics.
func ProviderPreparationFailure(platform string) *UpstreamFailoverError {
	return &UpstreamFailoverError{Platform: platform, StatusCode: 502, Stage: GatewayFailureStageProviderAuth, Scope: GatewayFailureScopeProvider, Reason: ProviderPreparationFailed, ProviderBlocked: true}
}

// MapStatus returns 502 for source statuses at least 500 and otherwise retains
// the supplied status. Conversion uses this for final client error output after
// provider health and recovery have used the original upstream status.
func MapStatus(status int) int {
	// Present server failures as gateway errors after health policy has used
	// the source status, keeping client display separate from that recovery decision.
	if status >= 500 {
		return 502
	}
	return status
}

// IsProviderFault reports whether a failed attempt should count against the
// selected provider's scheduling health. It excludes client cancellations,
// model-attribute and reasoning-effort errors, errors implementing
// NonProviderFaultError, non-provider-scoped UpstreamFailoverError values, and
// non-failover client-error HTTP statuses (400, 413, 422). A nil error with
// another status returns true so callers with only an explicit failure flag
// retain their decision.
func IsProviderFault(err error, statusCode int) bool {
	if err != nil {
		if nonFault, ok := errors.AsType[NonProviderFaultError](err); ok && nonFault.IsNonProviderFault() {
			return false
		}
		if routing.IsModelAttributeError(err) || errors.Is(err, context.Canceled) {
			return false
		}
		if _, ok := errors.AsType[*routing.ReasoningEffortOverLimitError](err); ok {
			return false
		}
		if failoverErr, ok := errors.AsType[*UpstreamFailoverError](err); ok {
			if !failoverErr.ShouldReportProviderScheduleFailure() ||
				failoverErr.Scope == GatewayFailureScopeRequest ||
				failoverErr.Scope == GatewayFailureScopeShared {
				return false
			}
			if statusCode == 0 {
				statusCode = failoverErr.StatusCode
			}
		}
	}
	return statusCode != 400 && statusCode != 413 && statusCode != 422
}

// ShouldFailover reports status eligibility for 401, 403, 429, 529, and all
// statuses at least 500. The request loop still decides whether its provider
// policy, output state, and remaining budget allow the indicated switch.
func ShouldFailover(status int) bool {
	switch status {
	case 401, 403, 429, 529:
		return true
	default:
		return status >= 500
	}
}

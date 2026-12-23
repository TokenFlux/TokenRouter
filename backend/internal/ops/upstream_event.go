package ops

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
)

// upstream_event.go defines and serializes diagnostic fields for individual
// upstream attempts.
// One gateway request can fail several upstream attempts before succeeding or
// returning its final error. Attempt records keep provider identity, upstream
// correlation, stage, and response diagnostics separate from the final client
// status; request-local monitoring and SLA suppression flags are evaluated
// before persisted JSON drops them.

// OpsUpstreamErrorEvent carries one observed upstream attempt for diagnostic
// JSON stored with an Ops error.
type OpsUpstreamErrorEvent struct {
	RecoveryAction   string `json:"recovery_action,omitempty"`            // action actually taken after this attempt
	RuleBody         []byte `json:"-"`                                    // borrowed only during synchronous rule matching
	AttemptNumber    int    `json:"attempt_number,omitempty"`             // local dispatch, independent of provider identity
	EventStatus      int    `json:"upstream_event_status_code,omitempty"` // explicit original protocol status
	ClassifiedStatus int    `json:"-"`                                    // policy input before administrator presentation

	// AtUnixMs records the attempt timestamp in milliseconds since the Unix epoch.
	// Zero omits the JSON field, and Ops sanitation replaces negative values with
	// zero.
	AtUnixMs int64 `json:"at_unix_ms,omitempty"`

	// Passthrough records a payload-forwarding branch using replacement
	// authentication. Gateway producers set the flag for their chosen execution
	// path, and it is retained in diagnostic attempt JSON.
	Passthrough bool `json:"passthrough,omitempty"`

	Platform     string `json:"platform,omitempty"`      // observed execution platform label
	ProviderID   int64  `json:"provider_id,omitempty"`   // observed execution provider identity
	ProviderName string `json:"provider_name,omitempty"` // observed provider display name

	UpstreamStatusCode int `json:"upstream_status_code,omitempty"` // observed upstream HTTP status
	// upstream request correlation alias
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`

	// UpstreamURL carries supplied endpoint diagnostic text. Append and
	// preparation paths trim it and Ops bounds its bytes; producers use
	// logredact.SafeUpstreamURL when query and fragment removal is required.
	UpstreamURL string `json:"upstream_url,omitempty"`

	// UpstreamResponseBody contains a captured upstream response supplied by the
	// producer. Ops sanitation bounds it before queueing and redacts supported
	// JSON credentials, while non-JSON text follows the byte-truncation path.
	UpstreamResponseBody string `json:"upstream_response_body,omitempty"`

	Kind string `json:"kind,omitempty"` // attempt outcome category label
	// Stage, Scope, and Reason distinguish credential acquisition failures from
	// inference outcomes when no HTTP status is available. prepareErrorLogInput
	// attributes the stored error to provider_auth when the last nonnil attempt
	// event has that stage.
	Stage  string `json:"stage,omitempty"`  // attempt execution stage label
	Scope  string `json:"scope,omitempty"`  // credential failure scope label
	Reason string `json:"reason,omitempty"` // credential failure reason label

	Message string `json:"message,omitempty"` // observed attempt message text
	Detail  string `json:"detail,omitempty"`  // observed attempt diagnostic payload

	// SkipMonitoring carries the attempt-local passthrough-rule decision and is
	// omitted from persisted JSON. Final-failure checks consult the latest event
	// when no request override wins, and recovered telemetry filters out flagged
	// attempts.
	SkipMonitoring bool `json:"-"`

	// SkipSLA carries the attempt-local SLA-exclusion decision and is omitted
	// from persisted JSON. Final-failure checks consult the latest event when no
	// request override wins, and recovered telemetry excludes SLA when every
	// remaining visible attempt carries this flag.
	SkipSLA bool `json:"-"`
}

// FailedAttempt is the bounded, body-free snapshot retained before diagnostic
// truncation. No client message participates in classification or rule matching.
type FailedAttempt struct {
	RecoveryAction string
	Number         int
	ProviderID     int64
	Platform       string
	HTTPStatus     int
	EventStatus    int
	Stage          string
	Kind           string
	Message        string
	SkipSLA        bool
	AtUnixMs       int64
}

// marshalOpsUpstreamErrors encodes a nonempty attempt list for optional
// error-log storage. Empty lists or an encoding failure return nil, and event
// JSON tags omit request-local SkipMonitoring from the stored value.
func marshalOpsUpstreamErrors(events []*OpsUpstreamErrorEvent) *string {
	if len(events) == 0 {
		return nil
	}
	// Error-log preparation consumes an optional JSON pointer. If encoding fails,
	// omit the attempt payload so callers do not persist malformed JSON text.
	raw, err := json.Marshal(events)
	if err != nil || len(raw) == 0 {
		return nil
	}
	s := string(raw)
	return &s
}

// attemptRow omits all bodies, copied headers and unrelated terminal details.
// A hidden terminal has no request error record and supplies no client error.
func (e *OpsInsertErrorLogInput) attemptRow(a FailedAttempt) *OpsInsertErrorLogInput {
	row := &OpsInsertErrorLogInput{
		RequestID: e.RequestID, ClientRequestID: e.ClientRequestID, UserID: e.UserID, APIKeyID: e.APIKeyID, GroupID: e.GroupID, ProviderID: &a.ProviderID,
		Platform: a.Platform, Model: e.Model, RequestPath: e.RequestPath, Stream: e.Stream, InboundEndpoint: e.InboundEndpoint, RequestedModel: e.RequestedModel, RequestType: e.RequestType,
		ErrorPhase: "upstream", ErrorOwner: "provider", ErrorSource: "upstream_http", ErrorType: a.Kind, Severity: e.Severity, ErrorMessage: a.Message,
		IsBusinessLimited: a.SkipSLA, IsCountTokens: e.IsCountTokens, CreatedAt: e.CreatedAt,
		RecoveryAction: a.RecoveryAction, StreamTurn: e.StreamTurn, AttemptNumber: a.Number, UpstreamEventStatusCode: a.EventStatus,
	}
	if !e.AttemptsOnly {
		row.ClientStatusCode = e.ClientStatusCode
		row.StatusCode = e.StatusCode
	}
	if row.Severity == "" {
		row.Severity = "P2"
	}
	if row.ErrorType == "" {
		row.ErrorType = "upstream_error"
	}
	if row.Platform == "" {
		row.Platform = e.Platform
	}
	if a.AtUnixMs > 0 {
		row.CreatedAt = time.UnixMilli(a.AtUnixMs)
	}
	if a.Stage == "provider_auth" {
		row.ErrorPhase = "provider_auth"
		row.ErrorSource = "gateway"
	}
	if a.HTTPStatus > 0 || row.ErrorPhase == "provider_auth" {
		row.UpstreamStatusCode = &a.HTTPStatus
	}
	return row
}

// DetachAttemptDiagnostics preserves searchable attempts when the terminal
// failure is local and cannot carry provider attribution or diagnostic bodies.
func (e *OpsInsertErrorLogInput) DetachAttemptDiagnostics() {
	e.captureAttempts()
	e.UpstreamErrors = nil
	e.UpstreamErrorsJSON = nil
}

// captureAttempts snapshots every visible failure before the separate detail
// budget applies. A positive dispatch ordinal can be observed more than once.
// @project-doc docs/operations/observability_and_data_lifecycle.md#attempt_storage
func (e *OpsInsertErrorLogInput) captureAttempts() {
	type dispatch struct {
		number   int
		provider int64
	}
	// Keep one compact allocation per batch, including in the queue's byte
	// estimate. Count eligible slots first so hidden bodies cannot inflate it.
	visible := 0
	for _, ev := range e.UpstreamErrors {
		if ev != nil && !ev.SkipMonitoring {
			visible++
		}
	}
	if visible == 0 {
		return
	}
	e.Attempts = make([]FailedAttempt, 0, visible)
	seen := make(map[dispatch]int)
	for i, ev := range e.UpstreamErrors {
		if ev == nil || ev.SkipMonitoring {
			continue
		}
		if ev.Kind == "" && ev.Stage == "" && ev.UpstreamStatusCode == 0 && ev.EventStatus == 0 && ev.Message == "" && ev.Detail == "" {
			continue
		}
		a := FailedAttempt{
			RecoveryAction: logredact.TruncateUTF8(ev.RecoveryAction, 16), Number: ev.AttemptNumber, ProviderID: max(ev.ProviderID, 0), Platform: logredact.TruncateUTF8(ev.Platform, 32), HTTPStatus: max(0, ev.UpstreamStatusCode),
			EventStatus: ev.EventStatus, Stage: logredact.TruncateUTF8(ev.Stage, 32), Kind: logredact.TruncateUTF8(ev.Kind, 64),
			Message: attemptMessage(ev), SkipSLA: ev.SkipSLA, AtUnixMs: ev.AtUnixMs,
		}
		if a.EventStatus < 400 || a.EventStatus > 599 {
			a.EventStatus = 0
		}
		if a.Number > 0 {
			if at, found := seen[dispatch{a.Number, a.ProviderID}]; found {
				prev := e.Attempts[at]
				if a.Message == "" {
					a.Message = prev.Message
				}
				if a.EventStatus == 0 {
					a.EventStatus = prev.EventStatus
				}
				if a.RecoveryAction == "" {
					a.RecoveryAction = prev.RecoveryAction
				}
				a.SkipSLA = a.SkipSLA || prev.SkipSLA
				e.Attempts[at] = a
				continue
			}
			seen[dispatch{a.Number, a.ProviderID}] = len(e.Attempts)
		} else {
			a.Number = i + 1
		}
		e.Attempts = append(e.Attempts, a)
	}
}

// attemptMessage keeps search independent of the diagnostic body budget.
// Credential failures and structured payloads expose only a reason label.
func attemptMessage(ev *OpsUpstreamErrorEvent) string {
	const limit = 512
	text := strings.TrimSpace(ev.Message)
	if ev.Stage == ErrorPhaseProviderAuth || text == "" || strings.HasPrefix(text, "sk-") || strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		return strings.Clone(logredact.TruncateUTF8(ev.Reason, 128))
	}
	text = logredact.TruncateUTF8(text, limit)
	// Strip invalid text before inspecting markers so separators cannot
	// hide a credential in the normalized search string.
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "")
	lower := strings.ToLower(text)
	for _, marker := range []string{"authorization", "bearer ", "cookie", "private_key", "prompt:", "prompt=", " sk-"} {
		if strings.Contains(lower, marker) {
			return strings.Clone(logredact.TruncateUTF8(ev.Reason, 128))
		}
	}
	// Avoid running the credential regexes on a plain status description.
	// Assignments need a delimiter and standalone tokens have a fixed prefix.
	if strings.ContainsAny(text, ":=") || strings.Contains(text, "GOCSPX-") || strings.Contains(text, "AIza") {
		text = logredact.RedactText(logredact.SanitizeUpstreamQueries(text), "api_key", "token")
	}
	return strings.Clone(logredact.TruncateUTF8(text, limit))
}

package httpapi

import (
	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// error_rule_binding.go binds administrator error rules to requests and
// applies matched status, message, and observation choices.
// Administrator error rules are resolved through a service bound to the HTTP
// request. An unmatched request retains its caller's default response tuple;
// a match chooses upstream or configured values and can suppress ordinary Ops
// logging or exclude the recorded error from SLA while leaving classification
// to earlier execution stages.
//
// Matched rules can retain upstream status or supply a configured code, and
// choose a safe extracted message or a configured message. The client
// category follows the final status, independent of health policy.

// errorPassthroughServiceContextKey stores the shared matcher used by output
// adapters when applying administrator response rules to this HTTP request.
const errorPassthroughServiceContextKey = "error_passthrough_service"

// attemptPolicy pins a matched rule (including a miss) to one observation.
// The body is borrowed for the synchronous match and is never cached here.
type attemptPolicy struct {
	event     *ops.OpsUpstreamErrorEvent
	rule      *errorpolicy.ErrorPassthroughRule
	evaluated bool
}

// BindErrorPassthroughService binds the shared error-rule service to this HTTP request.
// Nil context or service is ignored, leaving any previous binding intact.
// The pointer is stored directly, so request output uses the supplied service's
// current matching behavior rather than a copied rule set.
func BindErrorPassthroughService(c *gin.Context, svc *errorpolicy.ErrorPassthroughService) {
	if c == nil || svc == nil {
		return
	}
	c.Set(errorPassthroughServiceContextKey, svc)
}

// BoundErrorPassthroughService reads the error-rule service bound to this request.
// Nil contexts, missing keys, and other dynamic types return nil. The stored
// pointer is returned directly, including a typed nil pointer that leaves
// ApplyErrorPassthroughRule using its caller's defaults.
func BoundErrorPassthroughService(c *gin.Context) *errorpolicy.ErrorPassthroughService {
	if c == nil {
		return nil
	}
	v, ok := c.Get(errorPassthroughServiceContextKey)
	if !ok {
		return nil
	}
	svc, ok := v.(*errorpolicy.ErrorPassthroughService)
	if !ok {
		return nil
	}
	return svc
}

// ApplyErrorPassthroughRule chooses the final response tuple from a bound administrator rule.
// Missing service or no match returns the supplied defaults and false. A match
// returns the selected category and true, selecting status and message from
// upstream data unless the rule supplies a configured replacement.
//
// The match decision is separate from provider failure classification. This
// adapter updates only response selection and the request's skip-monitoring and
// skip-SLA flags; it does not dispatch another provider attempt. Enabled skip
// flags are set when matched, while a later rule without them leaves existing
// flags intact. Callers provide already captured upstream bytes and their
// chosen safe defaults.
func ApplyErrorPassthroughRule(
	c *gin.Context,
	platform string,
	upstreamStatus int,
	responseBody []byte,
	defaultStatus int,
	defaultErrType string,
	defaultErrMsg string,
) (status int, errType string, errMsg string, matched bool) {
	out, rule := SelectFailure(c, BoundErrorPassthroughService(c), platform, upstreamStatus, responseBody, errorpolicy.Response{Status: defaultStatus, Type: defaultErrType, Message: defaultErrMsg})
	ApplyOpsErrorRuleObservation(c, rule)
	return out.Status, out.Type, out.Message, rule != nil
}

// bindFailure evaluates the source once, before logs can be truncated or
// responses rewritten. Never retain raw error bytes in request snapshots.
func bindFailure(c *gin.Context, ev *ops.OpsUpstreamErrorEvent, wire int) {
	raw := ev.RuleBody
	ev.RuleBody = nil
	if wire >= 200 && wire < 300 && ev.EventStatus == 0 && len(raw) > 0 {
		ev.EventStatus = protocol.ExplicitFailureStatus(raw)
	}
	inferred := ev.ClassifiedStatus
	if inferred == 0 {
		inferred = ev.UpstreamStatusCode
	}
	f := errorpolicy.Classify(wire, ev.EventStatus, inferred)
	ev.ClassifiedStatus = f.Status
	ev.EventStatus = f.EventStatus
	if wire > 0 {
		ev.UpstreamStatusCode = wire
	}
	state := getOrCreateOpsRequestState(c)
	state.policy = attemptPolicy{event: ev}
	if ev.Stage == "provider_auth" || (inferred == 0 && ev.UpstreamStatusCode == 0 && ev.EventStatus == 0) {
		return
	}
	if svc := BoundErrorPassthroughService(c); svc != nil {
		state.policy.match(svc, ev.Platform, f.Status, raw)
	}
}

func (p *attemptPolicy) match(rules ErrorRuleMatcher, platform string, status int, body []byte) *errorpolicy.ErrorPassthroughRule {
	if !p.evaluated {
		p.rule = rules.MatchRule(platform, status, body)
		p.evaluated = body != nil
		if p.event != nil && p.rule != nil {
			p.event.SkipMonitoring = p.rule.SkipMonitoring
			p.event.SkipSLA = p.rule.SkipSLA
		}
	}
	return p.rule
}

// activePolicy rejects marks from another provider or earlier same-provider
// dispatch. Some non-HTTP operations never allocate an HTTP ordinal.
func activePolicy(c *gin.Context, platform string, status int) *attemptPolicy {
	state := opsRequestStateFromContext(c)
	if state == nil {
		return nil
	}
	ev := state.policy.event
	if ev == nil || ev.Platform != platform || ev.ClassifiedStatus != status {
		return nil
	}
	if id, ok := GetOpsProviderID(c); ok && id != ev.ProviderID {
		return nil
	}
	if ev.AttemptNumber > 0 && c.Request != nil {
		ref, _ := telemetry.CurrentDispatch(opsDispatchContext(c), ev.ProviderID, 0)
		if ref.Number > 0 && ref.Number != ev.AttemptNumber {
			return nil
		}
	}
	return &state.policy
}

// SelectFailure reuses the source match even when provider recovery supplied a
// sanitized envelope. Administrative actions never change the source evidence.
func SelectFailure(c *gin.Context, rules ErrorRuleMatcher, platform string, status int, body []byte, fallback errorpolicy.Response) (errorpolicy.Response, *errorpolicy.ErrorPassthroughRule) {
	if svc, ok := rules.(*errorpolicy.ErrorPassthroughService); rules == nil || (ok && svc == nil) {
		return fallback, nil
	}
	rule := matchAttemptRule(c, rules, platform, status, body)
	if rule == nil {
		return fallback, nil
	}
	var message string
	if rule.PassthroughBody {
		message = upstream.ExtractErrorMessage(body)
	}
	return rule.Resolve(status, message, fallback), rule
}

// ResolveUpstreamResponse chooses a public response without mutating the
// source status retained for recovery, attempt diagnostics and scheduling.
func ResolveUpstreamResponse(c *gin.Context, platform string, status int, body []byte, fallback errorpolicy.Response) errorpolicy.Response {
	st, kind, message, _ := ApplyErrorPassthroughRule(c, platform, status, body, fallback.Status, fallback.Type, fallback.Message)
	return errorpolicy.Response{Status: st, Type: kind, Message: message}
}

// MatchUpstreamRule reuses the rule selected for the active dispatch even
// when a protocol adapter supplies a sanitized copy of the failure.
func MatchUpstreamRule(c *gin.Context, platform string, status int, body []byte) *errorpolicy.ErrorPassthroughRule {
	rules := BoundErrorPassthroughService(c)
	if rules == nil {
		return nil
	}
	return matchAttemptRule(c, rules, platform, status, body)
}

func matchAttemptRule(c *gin.Context, rules ErrorRuleMatcher, platform string, status int, body []byte) *errorpolicy.ErrorPassthroughRule {
	if policy := activePolicy(c, platform, status); policy != nil {
		return policy.match(rules, platform, status, body)
	}
	return rules.MatchRule(platform, status, body)
}

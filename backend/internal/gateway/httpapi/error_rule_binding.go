package httpapi

import (
	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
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
	svc := BoundErrorPassthroughService(c)
	var rule *errorpolicy.ErrorPassthroughRule
	status, errType, errMsg, rule, matched = svc.ResolveResponse(
		platform,
		upstreamStatus,
		responseBody,
		defaultStatus,
		defaultErrType,
		defaultErrMsg,
		upstream.ExtractErrorMessage,
	)
	if !matched {
		return status, errType, errMsg, false
	}

	// Matched monitoring and SLA flags apply to the request's ordinary Ops
	// observation before returning the selected client response values.
	ApplyOpsErrorRuleObservation(c, rule)
	return status, errType, errMsg, true
}

// resolveUpstreamResponse chooses a public response without mutating the
// source status retained for recovery, attempt diagnostics and scheduling.
func resolveUpstreamResponse(c *gin.Context, platform string, status int, body []byte, fallback errorpolicy.Response) errorpolicy.Response {
	st, kind, message, _ := ApplyErrorPassthroughRule(c, platform, status, body, fallback.Status, fallback.Type, fallback.Message)
	return errorpolicy.Response{Status: st, Type: kind, Message: message}
}

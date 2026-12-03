package provider

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// request_headers.go applies filtered provider header overrides and reads
// individual normalized overrides.
// Provider header overrides pass through egress policy before reaching an
// upstream request. The provider record supplies an enabled, filtered map, and
// the applicator uses Anthropic wire casing so permitted replacements retain
// the platform's expected header spelling.

// TaskHeaderVars carries typed background-job attributes for provider header
// template rendering in packages that do not import egress directly.
type TaskHeaderVars struct {
	UserID         int64  // acting user identifier
	UserHash       string // provider-scoped acting user digest
	PayerID        int64  // funding user identifier
	PayerHash      string // provider-scoped funding user digest
	TeamID         int64  // optional credential team identifier
	TeamHash       string // provider-scoped team digest
	APIKeyID       int64  // optional credential identifier
	APIKeyHash     string // provider-scoped credential digest
	GroupID        int64  // optional target group identifier
	RequestID      string // task or batch correlation identifier
	RequestedModel string // client-requested model identifier
	UpstreamModel  string // mapped upstream model identifier
}

// ApplyProviderHeaderOverrides applies the record's filtered static header
// policy with Anthropic wire casing. Dynamic {{...}} entries are skipped;
// gateway callers with request context use ApplyProviderHeaderOverridesWithVars.
func ApplyProviderHeaderOverrides(value *provider.Record, headers http.Header) {
	ApplyProviderHeaderOverridesWithVars(value, nil, headers)
}

// ApplyProviderHeaderOverridesWithVars renders the record's enabled header
// templates against vars and applies surviving wire headers with Anthropic wire
// casing. Nil destination headers are skipped; allowed keys replace existing
// case variants, while protected keys and entries with missing variables are
// omitted. Request preparation applies final authentication afterward.
func ApplyProviderHeaderOverridesWithVars(value *provider.Record, vars egress.HeaderTemplateVars, headers http.Header) {
	if headers == nil {
		return
	}
	policy := egress.RequestPolicy(egress.RequestPolicyInput{Headers: value.HeaderOverridesWithVars(vars)})
	egressprovider.ApplyRequestHeaders(headers, policy, anthropic.ResolveWireCasing)
}

// ApplyProviderTaskHeaderOverrides maps typed background-job attributes and
// provider identity fields into canonical template variables before applying
// enabled header overrides. Nil or disabled records and nil destination headers
// return without allocating a variable map; nonpositive identifiers and blank
// strings are omitted so unavailable placeholders skip their entire header row.
func ApplyProviderTaskHeaderOverrides(value *provider.Record, task TaskHeaderVars, headers http.Header) {
	if value == nil || headers == nil || !value.IsHeaderOverrideEnabled() {
		return
	}
	vars := make(egress.HeaderTemplateVars, 14)
	if value.ID > 0 {
		vars[egress.HeaderVarProviderID] = strconv.FormatInt(value.ID, 10)
	}
	if name := strings.TrimSpace(value.Name); name != "" {
		vars[egress.HeaderVarProviderName] = name
	}
	if task.UserID > 0 {
		vars[egress.HeaderVarUserID] = strconv.FormatInt(task.UserID, 10)
	}
	if v := strings.TrimSpace(task.UserHash); v != "" {
		vars[egress.HeaderVarUserHash] = v
	}
	if task.PayerID > 0 {
		vars[egress.HeaderVarPayerID] = strconv.FormatInt(task.PayerID, 10)
	}
	if v := strings.TrimSpace(task.PayerHash); v != "" {
		vars[egress.HeaderVarPayerHash] = v
	}
	if task.TeamID > 0 {
		vars[egress.HeaderVarTeamID] = strconv.FormatInt(task.TeamID, 10)
	}
	if v := strings.TrimSpace(task.TeamHash); v != "" {
		vars[egress.HeaderVarTeamHash] = v
	}
	if task.APIKeyID > 0 {
		vars[egress.HeaderVarAPIKeyID] = strconv.FormatInt(task.APIKeyID, 10)
	}
	if v := strings.TrimSpace(task.APIKeyHash); v != "" {
		vars[egress.HeaderVarAPIKeyHash] = v
	}
	if task.GroupID > 0 {
		vars[egress.HeaderVarGroupID] = strconv.FormatInt(task.GroupID, 10)
	}
	if v := strings.TrimSpace(task.RequestID); v != "" {
		vars[egress.HeaderVarRequestID] = v
	}
	if v := strings.TrimSpace(task.RequestedModel); v != "" {
		vars[egress.HeaderVarModelRequest] = v
	}
	if v := strings.TrimSpace(task.UpstreamModel); v != "" {
		vars[egress.HeaderVarModelUpstream] = v
	}
	ApplyProviderHeaderOverridesWithVars(value, vars, headers)
}

// HeaderOverrideValue returns one enabled static override under its normalized
// lowercase key. Dynamic {{...}} entries return false without request variables.
func HeaderOverrideValue(value *provider.Record, lowerName string) (string, bool) {
	return HeaderOverrideValueWithVars(value, nil, lowerName)
}

// HeaderOverrideValueWithVars renders enabled overrides against vars and
// returns one entry under its normalized lowercase key. Absent, disabled, or
// skipped entries return false; callers supply the lowercase spelling.
func HeaderOverrideValueWithVars(value *provider.Record, vars egress.HeaderTemplateVars, lowerName string) (string, bool) {
	result, ok := value.HeaderOverridesWithVars(vars)[lowerName]
	return result, ok
}

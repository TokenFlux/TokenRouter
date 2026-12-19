package provider

import (
	"net/http"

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

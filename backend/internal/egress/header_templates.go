package egress

import (
	"strings"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// header_templates.go validates and renders {{...}} placeholders in provider
// request-header overrides. Outbound header overrides mix static strings, JSON
// literals, and dynamic request attributes such as user, team, credential,
// group, model, and provider identities. Only a double opening brace "{{"
// begins a placeholder, leaving standalone closing braces "}}" inside JSON
// literals untouched while rejecting unclosed placeholders, empty placeholders,
// and unknown variable names during configuration writes.
//
// Request-time rendering evaluates placeholders in a single pass against
// caller-supplied variables and treats any missing or blank variable as an
// inapplicable override. Skipping the entire entry when a variable is absent
// prevents partial prefixes such as "user_" from reaching upstream relays
// during background connectivity tests, model synchronization, or personal-key
// requests that reference team fields.

// Supported template variable names and placeholder delimiters govern write
// validation and single-pass substitution for provider request-header values.
const (
	HeaderVarUserID        = "user.id"         // acting user identifier
	HeaderVarUserHash      = "user.hash"       // provider-scoped acting user digest
	HeaderVarUserUsername  = "user.username"   // acting account display username
	HeaderVarUserEmail     = "user.email"      // acting account verified email
	HeaderVarPayerID       = "payer.id"        // funding user identifier
	HeaderVarPayerHash     = "payer.hash"      // provider-scoped funding user digest
	HeaderVarTeamID        = "team.id"         // credential team identifier
	HeaderVarTeamHash      = "team.hash"       // provider-scoped team digest
	HeaderVarTeamName      = "team.name"       // credential team display name
	HeaderVarAPIKeyID      = "api_key.id"      // gateway credential identifier
	HeaderVarAPIKeyHash    = "api_key.hash"    // provider-scoped credential digest
	HeaderVarAPIKeyName    = "api_key.name"    // gateway credential display name
	HeaderVarGroupID       = "group.id"        // effective request group identifier
	HeaderVarGroupName     = "group.name"      // effective request group name
	HeaderVarRequestID     = "request.id"      // internal gateway request identifier
	HeaderVarClientIP      = "client.ip"       // resolved client IP literal
	HeaderVarModelRequest  = "model.requested" // client requested model identifier
	HeaderVarModelUpstream = "model.upstream"  // provider mapped model identifier
	HeaderVarProviderID    = "provider.id"     // selected upstream provider identifier
	HeaderVarProviderName  = "provider.name"   // selected upstream provider name

	headerTemplateOpen  = "{{" // opening template delimiter
	headerTemplateClose = "}}" // closing template delimiter
)

// headerTemplateAllowedVars lists the canonical placeholder names accepted by
// configuration validation and request-time template substitution.
var headerTemplateAllowedVars = map[string]struct{}{
	HeaderVarUserID:        {},
	HeaderVarUserHash:      {},
	HeaderVarUserUsername:  {},
	HeaderVarUserEmail:     {},
	HeaderVarPayerID:       {},
	HeaderVarPayerHash:     {},
	HeaderVarTeamID:        {},
	HeaderVarTeamHash:      {},
	HeaderVarTeamName:      {},
	HeaderVarAPIKeyID:      {},
	HeaderVarAPIKeyHash:    {},
	HeaderVarAPIKeyName:    {},
	HeaderVarGroupID:       {},
	HeaderVarGroupName:     {},
	HeaderVarRequestID:     {},
	HeaderVarClientIP:      {},
	HeaderVarModelRequest:  {},
	HeaderVarModelUpstream: {},
	HeaderVarProviderID:    {},
	HeaderVarProviderName:  {},
}

// HeaderTemplateVars maps canonical template variable names to per-request string values.
type HeaderTemplateVars map[string]string

// NormalizeHeaderTemplateValue validates any {{...}} placeholders in value and
// canonicalizes whitespace inside each placeholder. Values without "{{" return
// unchanged, while unclosed braces, nested opening braces, empty placeholders,
// and unknown variable names return a 400 INVALID_HEADER_OVERRIDE error naming lowerHeaderName.
func NormalizeHeaderTemplateValue(lowerHeaderName, value string) (string, error) {
	if !strings.Contains(value, headerTemplateOpen) {
		return value, nil
	}

	var builder strings.Builder
	builder.Grow(len(value))
	rest := value
	for {
		before, afterOpen, foundOpen := strings.Cut(rest, headerTemplateOpen)
		if !foundOpen {
			_, _ = builder.WriteString(rest)
			break
		}
		_, _ = builder.WriteString(before)
		rawVar, afterClose, foundClose := strings.Cut(afterOpen, headerTemplateClose)
		if !foundClose {
			return "", infraerrors.Newf(infraerrors.Category(400), "INVALID_HEADER_OVERRIDE",
				"header %q has an unclosed template placeholder", lowerHeaderName)
		}
		if strings.Contains(rawVar, headerTemplateOpen) {
			return "", infraerrors.Newf(infraerrors.Category(400), "INVALID_HEADER_OVERRIDE",
				"header %q has nested template braces", lowerHeaderName)
		}
		varName := strings.TrimSpace(rawVar)
		if varName == "" {
			return "", infraerrors.Newf(infraerrors.Category(400), "INVALID_HEADER_OVERRIDE",
				"header %q has an empty template placeholder", lowerHeaderName)
		}
		if !IsValidHeaderTemplateVariable(varName) {
			return "", infraerrors.Newf(infraerrors.Category(400), "INVALID_HEADER_OVERRIDE",
				"header %q uses unknown template variable %q", lowerHeaderName, varName)
		}
		_, _ = builder.WriteString(headerTemplateOpen)
		_, _ = builder.WriteString(varName)
		_, _ = builder.WriteString(headerTemplateClose)
		rest = afterClose
	}
	return builder.String(), nil
}

// RenderHeaderTemplateValue substitutes {{...}} placeholders in a single pass
// using vars and returns the trimmed wire value with an applicability flag.
// Static values without "{{" return trimmed text when nonempty.
//
// Any unclosed placeholder, unknown variable name, or variable whose trimmed
// value in vars is empty causes the entire template to return ("", false).
// Substituted values are written verbatim without re-scanning for "{{", so
// user-controlled names containing braces cannot trigger secondary expansion.
func RenderHeaderTemplateValue(value string, vars HeaderTemplateVars) (string, bool) {
	if !strings.Contains(value, headerTemplateOpen) {
		trimmed := strings.TrimSpace(value)
		return trimmed, trimmed != ""
	}

	var builder strings.Builder
	builder.Grow(len(value))
	rest := value
	for {
		before, afterOpen, foundOpen := strings.Cut(rest, headerTemplateOpen)
		if !foundOpen {
			_, _ = builder.WriteString(rest)
			break
		}
		_, _ = builder.WriteString(before)
		rawVar, afterClose, foundClose := strings.Cut(afterOpen, headerTemplateClose)
		if !foundClose {
			return "", false
		}
		if strings.Contains(rawVar, headerTemplateOpen) {
			return "", false
		}
		varName := strings.TrimSpace(rawVar)
		if !IsValidHeaderTemplateVariable(varName) {
			return "", false
		}
		resolved := strings.TrimSpace(vars[varName])
		// Omit the entire header when any referenced context attribute is unavailable
		// so background probes and personal keys never emit partial prefix or suffix text.
		if resolved == "" {
			return "", false
		}
		_, _ = builder.WriteString(resolved)
		rest = afterClose
	}

	rendered := strings.TrimSpace(builder.String())
	if rendered == "" {
		return "", false
	}
	return rendered, true
}

// IsValidHeaderTemplateVariable reports whether name is a registered canonical
// placeholder key accepted in provider header templates.
func IsValidHeaderTemplateVariable(name string) bool {
	_, ok := headerTemplateAllowedVars[name]
	return ok
}

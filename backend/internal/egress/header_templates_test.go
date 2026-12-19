package egress

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// header_templates_test.go tests write-time placeholder validation, canonical
// spacing normalization, single-pass substitution, whole-entry omission for
// missing variables, and wire-header safety checks. Fixtures exercise both JSON
// literal headers and adversarial variable values containing nested braces or
// control characters so template expansion stays single-pass and RFC-safe.

// TestNormalizeHeaderTemplateValueAcceptsKnownVariablesAndJSONLiterals supplies
// every supported variable, inner whitespace, and nested JSON closing braces.
// Normalization must canonicalize placeholder spacing while preserving JSON text.
func TestNormalizeHeaderTemplateValueAcceptsKnownVariablesAndJSONLiterals(t *testing.T) {
	allVars := []string{
		HeaderVarUserID,
		HeaderVarUserHash,
		HeaderVarUserUsername,
		HeaderVarUserEmail,
		HeaderVarPayerID,
		HeaderVarPayerHash,
		HeaderVarTeamID,
		HeaderVarTeamHash,
		HeaderVarTeamName,
		HeaderVarAPIKeyID,
		HeaderVarAPIKeyHash,
		HeaderVarAPIKeyName,
		HeaderVarGroupID,
		HeaderVarGroupName,
		HeaderVarRequestID,
		HeaderVarClientIP,
		HeaderVarModelRequest,
		HeaderVarModelUpstream,
		HeaderVarProviderID,
		HeaderVarProviderName,
	}
	for _, variable := range allVars {
		got, err := NormalizeHeaderTemplateValue("x-test", "prefix_{{ "+variable+" }}_suffix")
		require.NoError(t, err, "variable %q should be accepted", variable)
		require.Equal(t, "prefix_{{"+variable+"}}_suffix", got)
	}

	jsonLiteral := `{"scope":{"enabled":true}}`
	got, err := NormalizeHeaderTemplateValue("x-json", jsonLiteral)
	require.NoError(t, err)
	require.Equal(t, jsonLiteral, got)
}

// TestNormalizeHeaderTemplateValueRejectsMalformedAndUnknownPlaceholders submits
// unclosed braces, nested opening braces, empty placeholders, and unknown names.
// Write validation must reject each malformed value before persistence.
func TestNormalizeHeaderTemplateValueRejectsMalformedAndUnknownPlaceholders(t *testing.T) {
	invalid := []string{
		"{{user.id",
		"prefix-{{user.id",
		"{{}}",
		"{{   }}",
		"{{ {{user.id}} }}",
		"{{user.unknown}}",
		"{{USER.ID}}",
	}
	for _, input := range invalid {
		_, err := NormalizeHeaderTemplateValue("x-end-user-id", input)
		require.Error(t, err, "input %q should be rejected", input)

		creds := map[string]any{
			"header_override_enabled": true,
			"header_overrides":        map[string]any{"X-End-User-Id": input},
		}
		require.Error(t, NormalizeHeaderOverrideCredentials(creds), "credentials with %q should fail", input)
	}
}

// TestResolveHeaderOverridesWithVarsRendersAndSkipsMissingContext evaluates
// static headers, single-variable headers, and composite templates with partial
// or nil variable maps. Entries referencing an absent variable must be omitted
// completely while static headers and fully resolved templates survive.
func TestResolveHeaderOverridesWithVarsRendersAndSkipsMissingContext(t *testing.T) {
	configured := map[string]string{
		"User-Agent":      "custom-gateway/1.0",
		"X-End-User-Id":   "{{ user.id }}",
		"X-End-User-Hash": "tr_{{user.hash}}",
		"X-Team-Scope":    "{{team.id}}:{{user.id}}",
		"X-JSON":          `{"meta":{"v":1}}`,
	}

	// Background probes supply nil variables; only static headers may be emitted.
	probeHeaders := ResolveHeaderOverridesWithVars(configured, nil)
	require.Equal(t, map[string]string{
		"user-agent": "custom-gateway/1.0",
		"x-json":     `{"meta":{"v":1}}`,
	}, probeHeaders)

	// Personal-key requests omit team.id; the composite team header must be skipped rather than emitting ":42".
	personalHeaders := ResolveHeaderOverridesWithVars(configured, HeaderTemplateVars{
		HeaderVarUserID:   "42",
		HeaderVarUserHash: "9f86d081884c7d659a2feaa0c55ad015",
	})
	require.Equal(t, map[string]string{
		"user-agent":      "custom-gateway/1.0",
		"x-end-user-id":   "42",
		"x-end-user-hash": "tr_9f86d081884c7d659a2feaa0c55ad015",
		"x-json":          `{"meta":{"v":1}}`,
	}, personalHeaders)

	// Team-key requests supply team.id and emit all configured entries.
	teamHeaders := ResolveHeaderOverridesWithVars(configured, HeaderTemplateVars{
		HeaderVarUserID:   "42",
		HeaderVarUserHash: "9f86d081884c7d659a2feaa0c55ad015",
		HeaderVarTeamID:   "7",
	})
	require.Equal(t, "7:42", teamHeaders["x-team-scope"])
}

// TestResolveHeaderOverridesWithVarsBlocksSecondaryExpansionAndInvalidWireValues
// supplies variable values containing template syntax, control characters, and
// oversized text. Single-pass rendering must keep literal braces in RequestPolicy
// while dropping rendered values that violate HTTP header syntax or size bounds.
func TestResolveHeaderOverridesWithVarsBlocksSecondaryExpansionAndInvalidWireValues(t *testing.T) {
	resolved := ResolveHeaderOverridesWithVars(map[string]string{
		"X-Key-Name": "{{api_key.name}}",
		"X-CRLF":     "{{user.username}}",
		"X-Too-Long": "prefix-{{model.requested}}",
	}, HeaderTemplateVars{
		HeaderVarAPIKeyName:   "literal-{{user.email}}-{{unclosed",
		HeaderVarUserUsername: "bad\r\nname",
		HeaderVarModelRequest: strings.Repeat("m", 8192),
	})

	require.Equal(t, map[string]string{
		"x-key-name": "literal-{{user.email}}-{{unclosed",
	}, resolved)

	policy := RequestPolicy(RequestPolicyInput{Headers: resolved})
	require.Equal(t, "literal-{{user.email}}-{{unclosed", policy.Headers["x-key-name"])
}

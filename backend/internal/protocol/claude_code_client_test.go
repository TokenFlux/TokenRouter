package protocol

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// claude_code_client_test.go verifies canonical Claude Code client-surface
// parsing, slice normalization, and allowlist evaluation for group and provider
// admission rules.

// TestParseClaudeCodeClientType supplies canonical, padded, mixed-case, and
// unknown strings, verifying accepted canonical outputs and rejection of
// unrecognized labels.
func TestParseClaudeCodeClientType(t *testing.T) {
	cases := []struct {
		raw    string
		want   ClaudeCodeClientType
		wantOK bool
	}{
		{raw: "cli", want: ClaudeCodeClientCLI, wantOK: true},
		{raw: "  Desktop ", want: ClaudeCodeClientDesktop, wantOK: true},
		{raw: "VSCODE", want: ClaudeCodeClientVSCode, wantOK: true},
		{raw: "sdk", want: ClaudeCodeClientSDK, wantOK: true},
		{raw: "other", want: ClaudeCodeClientOther, wantOK: true},
		{raw: "", want: "", wantOK: false},
		{raw: "browser", want: "", wantOK: false},
	}

	for _, tc := range cases {
		got, ok := ParseClaudeCodeClientType(tc.raw)
		require.Equal(t, tc.wantOK, ok, "input=%q", tc.raw)
		require.Equal(t, tc.want, got, "input=%q", tc.raw)
	}
}

// TestNormalizeClaudeCodeClientTypes verifies nil versus empty preservation,
// canonical reordering with deduplication, and indexed errors on unknown items.
func TestNormalizeClaudeCodeClientTypes(t *testing.T) {
	gotNil, err := NormalizeClaudeCodeClientTypes(nil)
	require.NoError(t, err)
	require.Nil(t, gotNil)

	gotEmpty, err := NormalizeClaudeCodeClientTypes([]ClaudeCodeClientType{})
	require.NoError(t, err)
	require.NotNil(t, gotEmpty)
	require.Empty(t, gotEmpty)

	gotOrdered, err := NormalizeClaudeCodeClientTypes([]ClaudeCodeClientType{
		"OTHER",
		"desktop",
		"cli",
		"Desktop",
	})
	require.NoError(t, err)
	require.Equal(t, []ClaudeCodeClientType{
		ClaudeCodeClientCLI,
		ClaudeCodeClientDesktop,
		ClaudeCodeClientOther,
	}, gotOrdered)

	_, err = NormalizeClaudeCodeClientTypes([]ClaudeCodeClientType{"cli", "unknown"})
	require.ErrorContains(t, err, `claude_code_allowed_clients[1] contains unknown client type "unknown"`)
}

// TestAllowsClaudeCodeClient exercises unrestricted pass-through, legacy nil
// allowlists, explicit subset matching, and empty-slice or non-Claude rejection.
func TestAllowsClaudeCodeClient(t *testing.T) {
	require.True(t, AllowsClaudeCodeClient(false, []ClaudeCodeClientType{ClaudeCodeClientCLI}, ""))
	require.False(t, AllowsClaudeCodeClient(true, nil, ""))
	require.False(t, AllowsClaudeCodeClient(true, nil, "invalid"))

	for _, surface := range AllClaudeCodeClientTypes() {
		require.True(t, AllowsClaudeCodeClient(true, nil, surface))
	}

	onlyDesktopAndVSCode := []ClaudeCodeClientType{ClaudeCodeClientDesktop, ClaudeCodeClientVSCode}
	require.True(t, AllowsClaudeCodeClient(true, onlyDesktopAndVSCode, ClaudeCodeClientDesktop))
	require.True(t, AllowsClaudeCodeClient(true, onlyDesktopAndVSCode, "VSCODE"))
	require.False(t, AllowsClaudeCodeClient(true, onlyDesktopAndVSCode, ClaudeCodeClientCLI))
	require.False(t, AllowsClaudeCodeClient(true, []ClaudeCodeClientType{}, ClaudeCodeClientCLI))
}

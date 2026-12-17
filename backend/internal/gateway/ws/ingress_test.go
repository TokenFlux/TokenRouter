package ws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResponseHeaderValueMatchesCaseInsensitively checks canonical, lowercase,
// mixed-case, empty-slice, and absent header maps for the WS turn-state header.
// It verifies that HTTP bridge turn-state extraction matches headers without relying on net/http canonicalization.
func TestResponseHeaderValueMatchesCaseInsensitively(t *testing.T) {
	require.Empty(t, responseHeaderValue(nil, wsTurnStateHeader))
	require.Empty(t, responseHeaderValue(map[string][]string{}, wsTurnStateHeader))
	require.Empty(t, responseHeaderValue(map[string][]string{wsTurnStateHeader: {}}, wsTurnStateHeader))
	require.Equal(t, "canonical", responseHeaderValue(map[string][]string{
		"X-Codex-Turn-State": {"canonical", "second"},
	}, wsTurnStateHeader))
	require.Equal(t, "lowercase", responseHeaderValue(map[string][]string{
		"x-codex-turn-state": {"lowercase"},
	}, wsTurnStateHeader))
	require.Equal(t, "mixed", responseHeaderValue(map[string][]string{
		"X-CODEX-TURN-STATE": {"mixed"},
	}, wsTurnStateHeader))
	require.Equal(t, "canonical", responseHeaderValue(map[string][]string{
		"X-Codex-Turn-State": {"canonical"},
		"x-codex-turn-state": {"lowercase"},
	}, wsTurnStateHeader))
}

// TestRestoreReplayUpdate rewinds only the active fixed update. The cached
// root and older turns must retain their exact settings on replacement.
func TestRestoreReplayUpdate(t *testing.T) {
	raw := []byte(`{"reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"configuration_update","reasoning":{"effort":"medium"}}]}`)
	restored, err := restoreReplayUpdate(raw, new("high"))
	require.NoError(t, err)
	require.JSONEq(t, `{"reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"configuration_update","reasoning":{"effort":"high"}}]}`, string(restored))
	for _, requested := range []*string{nil, new("persistent")} {
		unchanged, err := restoreReplayUpdate(raw, requested)
		require.NoError(t, err)
		require.Equal(t, raw, unchanged)
	}
}

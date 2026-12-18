package generation

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMediaErrorPoliciesPreserveLazySideEffectsAndPriority injects early
// content and image-recovery
// decisions. Each case checks that its selected result bypasses later
// callbacks, including health effects or ordinary failover classification.
func TestMediaErrorPoliciesPreserveLazySideEffectsAndPriority(t *testing.T) {
	// Leave unreachable callbacks unbound or make them fail the case, so each
	// early decision protects its ordering before later effects can run.
	t.Run("grok content wins over custom generic", func(t *testing.T) {
		var response ErrorResponse
		err := ResolveGrokFailure(403, "upstream", GrokFailurePorts{ContentRejection: func() (bool, string) { return true, "policy" }, Observe: func(kind, message string) { require.Equal(t, "http_error", kind); require.Equal(t, "policy", message) }, Write: func(v ErrorResponse) { response = v }, Generic: func() bool { t.Fatal("content rejection must precede generic policy"); return true }})
		require.EqualError(t, err, "grok content policy rejection: policy")
		require.Equal(t, 403, response.Status)
	})
	t.Run("image auth recovery never enters ordinary policy", func(t *testing.T) {
		retry, err := ResolveImageFailure(ImageFailurePorts{Recover: func() (bool, error) { return true, nil }, Failover: func() bool { t.Fatal("already recovered"); return true }})
		require.True(t, retry)
		require.NoError(t, err)
	})
}

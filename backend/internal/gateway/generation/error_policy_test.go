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
	t.Run("image http failure applies policy once for generic error", func(t *testing.T) {
		policyCalls := 0
		var written ErrorResponse
		retry, err := ResolveImageHTTPFailure(500, "boom", ImageResponseFailurePorts{
			Recover:      func() (bool, error) { return false, nil },
			CyberMessage: func() (string, bool) { return "", false },
			ApplyPolicy:  func() { policyCalls++ },
			Generic:      func() bool { return true },
			Failover:     func() bool { t.Fatal("generic must precede failover"); return true },
			Observe:      func(kind, _ string) { require.Equal(t, "http_error", kind) },
			Write:        func(v ErrorResponse) error { written = v; return nil },
			Rewrite:      func() (ErrorResponse, bool) { t.Fatal("generic must precede rewrite"); return ErrorResponse{}, false },
			DefaultResponse: func() error {
				t.Fatal("generic must precede default response")
				return nil
			},
		})
		require.False(t, retry)
		require.NoError(t, err)
		require.Equal(t, 1, policyCalls)
		require.Equal(t, 500, written.Status)
		require.Equal(t, "Upstream gateway error", written.Message)
	})
	t.Run("image http failure cyber warning skips policy", func(t *testing.T) {
		retry, err := ResolveImageHTTPFailure(400, "blocked", ImageResponseFailurePorts{
			CyberMessage: func() (string, bool) { return "cyber blocked", true },
			ApplyPolicy:  func() { t.Fatal("cyber warning must precede policy") },
			Write:        func(v ErrorResponse) error { require.Equal(t, "cyber blocked", v.Message); return nil },
			WrapCyber:    func(cause error) error { return cause },
		})
		require.False(t, retry)
		require.ErrorContains(t, err, "cyber blocked")
	})
	t.Run("image http failure applies policy once for failover", func(t *testing.T) {
		policyCalls := 0
		var observedKind string
		retry, err := ResolveImageHTTPFailure(429, "rate limit", ImageResponseFailurePorts{
			ApplyPolicy: func() { policyCalls++ },
			Generic:     func() bool { return false },
			Failover:    func() bool { return true },
			Observe:     func(kind, _ string) { observedKind = kind },
			NewFailover: func() error { return nil },
		})
		require.False(t, retry)
		require.NoError(t, err)
		require.Equal(t, 1, policyCalls)
		require.Equal(t, "failover", observedKind)
	})
}

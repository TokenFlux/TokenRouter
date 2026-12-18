package search

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAlphaFailure(t *testing.T) {
	t.Run("alpha 401 leaves health alone", func(t *testing.T) {
		var prepared bool
		expected := errors.New("typed failure")
		err := ResolveAlphaFailure(401, AlphaFailurePorts{Failover: func() bool { return true }, Prepare: func() { prepared = true }, ApplySideEffects: func() bool { t.Fatal("401 tool rejection is not global credential failure"); return false }, NewFailover: func(disabled bool) error { require.True(t, prepared); require.False(t, disabled); return expected }})
		require.ErrorIs(t, err, expected)
	})
	require.False(t, AlphaProviderErrorSideEffects(401))
	require.False(t, AlphaProviderErrorSideEffects(404))
	require.True(t, AlphaProviderErrorSideEffects(429))
	require.True(t, AlphaEndpointUnsupported(true, 405))
	require.False(t, AlphaEndpointUnsupported(false, 405))
}

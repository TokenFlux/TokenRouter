package inference

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAlphaFailure(t *testing.T) {
	require.False(t, AlphaProviderErrorSideEffects(401))
	require.False(t, AlphaProviderErrorSideEffects(404))
	require.True(t, AlphaProviderErrorSideEffects(429))
	require.True(t, AlphaEndpointUnsupported(true, 405))
	require.False(t, AlphaEndpointUnsupported(false, 405))
}

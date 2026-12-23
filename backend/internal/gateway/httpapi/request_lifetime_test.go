package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRequestLifetimeUsesSharedOwnerWithoutNewState supplies an application-
// style counter and release callback. Beginning a request increments that
// counter, and invoking the returned release restores it to zero.
func TestRequestLifetimeUsesSharedOwnerWithoutNewState(t *testing.T) {
	active := 0
	scope := RequestLifetime{}
	scope.BindRequestActivity(func() (func(), error) { active++; return func() { active-- }, nil })
	done, accepted := scope.BeginRequest(nil, "openai")
	require.True(t, accepted)
	require.Equal(t, 1, active)
	done()
	require.Zero(t, active)
}

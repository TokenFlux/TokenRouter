package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
)

// mustAPIKeyResponseModels retrieves response model stages from the request's
// redirect trace. The helper fails the test when the trace is absent before
// returning the captured ResponseModels slice.
func mustAPIKeyResponseModels(t *testing.T, ctx context.Context) []string {
	t.Helper()
	trace, ok := modeltrace.FromContext(ctx)
	require.True(t, ok)
	return trace.ResponseModels()
}

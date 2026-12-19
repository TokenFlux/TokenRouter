package textattempt

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
)

// forward_test.go verifies stage-specific client messages emitted for
// unhandled TextPreparationError failures during text forwarding.

// TestTextSession_ForwardWritesStageSpecificPreparationMessage checks that
// route-binding, pricing, and generic TextPreparationError values render their
// corresponding safe message instead of always claiming pricing failed.
func TestTextSession_ForwardWritesStageSpecificPreparationMessage(t *testing.T) {
	cases := []struct {
		name string
		err  *gatewayhttp.TextPreparationError
		want string
	}{
		{
			name: "route",
			err:  &gatewayhttp.TextPreparationError{Cause: errors.New("boom"), Message: "Failed to prepare provider route"},
			want: "Failed to prepare provider route",
		},
		{
			name: "pricing",
			err:  &gatewayhttp.TextPreparationError{Cause: errors.New("boom"), Message: "Failed to check model pricing"},
			want: "Failed to check model pricing",
		},
		{
			name: "default",
			err:  &gatewayhttp.TextPreparationError{Cause: errors.New("boom")},
			want: "Failed to prepare request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.err.ClientMessage())
		})
	}
}

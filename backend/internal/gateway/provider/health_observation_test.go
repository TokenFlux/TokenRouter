package provider

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// TestUpdateSessionWindow_EmptyHeadersSkipsOptionalDependencies passes nil,
// empty, and unrelated headers with no health service or provider. Each call
// completes without panicking because no session-window observation needs
// recording.
func TestUpdateSessionWindow_EmptyHeadersSkipsOptionalDependencies(t *testing.T) {
	var service *provideradapter.UpstreamHealth

	for name, headers := range map[string]http.Header{"nil": nil, "empty": {}, "unrelated": {"Content-Type": {"application/json"}}} {
		t.Run(name, func(t *testing.T) {
			require.NotPanics(t, func() {
				ObserveExecutionSessionWindow(context.Background(), service, nil,

					headers)
			})
		})
	}
}

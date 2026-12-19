package failover

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

type stubNonProviderFaultError struct {
	nonFault bool
}

func (e stubNonProviderFaultError) Error() string            { return "stub" }
func (e stubNonProviderFaultError) IsNonProviderFault() bool { return e.nonFault }

// TestUpstreamFailoverErrorNextProviderActionPreservesLegacyRetry supplies zero,
// explicit retry, and stop actions. The zero action keeps provider-switch
// permission while explicit stop denies it, matching the legacy caller default.
func TestUpstreamFailoverErrorNextProviderActionPreservesLegacyRetry(t *testing.T) {
	t.Parallel()

	require.True(t, (&UpstreamFailoverError{}).ShouldRetryNextProvider())
	require.True(t, (&UpstreamFailoverError{NextProviderAction: NextProviderRetry}).ShouldRetryNextProvider())
	require.False(t, (&UpstreamFailoverError{NextProviderAction: NextProviderStop}).ShouldRetryNextProvider())
}

// TestIsProviderFault verifies the unified scheduling failure predicate across
// client errors, cancellation, policy errors, scoped failover errors, and HTTP
// status codes.
func TestIsProviderFault(t *testing.T) {
	t.Parallel()

	require.True(t, IsProviderFault(nil, 0))
	require.True(t, IsProviderFault(nil, 500))
	require.False(t, IsProviderFault(nil, 400))
	require.False(t, IsProviderFault(nil, 413))
	require.False(t, IsProviderFault(nil, 422))

	require.False(t, IsProviderFault(stubNonProviderFaultError{nonFault: true}, 403))
	require.False(t, IsProviderFault(fmt.Errorf("wrap: %w", stubNonProviderFaultError{nonFault: true}), 500))
	require.True(t, IsProviderFault(stubNonProviderFaultError{nonFault: false}, 500))

	require.False(t, IsProviderFault(context.Canceled, 500))
	require.False(t, IsProviderFault(apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "bad"), 400))
	require.False(t, IsProviderFault(&routing.ReasoningEffortOverLimitError{}, 400))

	require.True(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 502}, 0))
	require.False(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 400}, 0))
	require.False(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 502, Scope: GatewayFailureScopeRequest}, 0))
	require.False(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 502, Scope: GatewayFailureScopeShared}, 0))
	require.False(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 401, Stage: GatewayFailureStageProviderAuth}, 0))
	require.True(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 401, Stage: GatewayFailureStageProviderAuth, Scope: GatewayFailureScopeProvider}, 0))
	require.False(t, IsProviderFault(&UpstreamFailoverError{StatusCode: 400, Stage: GatewayFailureStageProviderAuth, Scope: GatewayFailureScopeProvider}, 0))

	plain := errors.New("boom")
	require.False(t, IsProviderFault(plain, 400))
	require.False(t, IsProviderFault(plain, 413))
	require.False(t, IsProviderFault(plain, 422))
	require.True(t, IsProviderFault(plain, 403))
	require.True(t, IsProviderFault(plain, 429))
	require.True(t, IsProviderFault(plain, 502))
}

package failover_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
)

// TestOpenAIFirstOutputFailoverStopsAfterOneProviderSwitch passes eligible
// first-output failures through the public recovery budget. The first call
// consumes one switch, and the second reports exhaustion without increasing
// it.
func TestOpenAIFirstOutputFailoverStopsAfterOneProviderSwitch(t *testing.T) {
	failoverErr := &forwardcore.UpstreamFailoverError{SafeToFailoverAfterWrite: true}
	count := 0

	require.False(t, failover.FirstOutputExhausted(failoverErr.SafeToFailoverAfterWrite, &count))
	require.Equal(t, 1, count)
	require.True(t, failover.FirstOutputExhausted(failoverErr.SafeToFailoverAfterWrite, &count))
	require.Equal(t, 1, count)
}

// TestRecoveryBudgetsSurviveFallback drives three providers in two groups.
// Only temporary 503 exclusions can reopen and the timer runs once.
func TestRecoveryBudgetsSurviveFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		state := failover.NewFailoverState[*forwardcore.UpstreamFailoverError](3)
		fail := &forwardcore.UpstreamFailoverError{StatusCode: 503}
		state.Exclude(99)
		require.Equal(t, failover.FailoverContinue, state.Recover(ctx, nil, failover.Recovery{ProviderID: 1}, fail))
		started := time.Now()
		require.Equal(t, failover.FailoverContinue, state.HandleSelectionExhausted(ctx))
		require.Equal(t, failover.SingleProviderBackoffDelay, time.Since(started))
		require.Contains(t, state.FailedProviderIDs, int64(99))
		require.NotContains(t, state.FailedProviderIDs, int64(1))
		require.Equal(t, failover.FailoverContinue, state.Recover(ctx, nil, failover.Recovery{ProviderID: 2}, fail))
		require.Equal(t, failover.FailoverExhausted, state.HandleSelectionExhausted(ctx))
		require.True(t, state.BeginFallback())
		require.Empty(t, state.FailedProviderIDs)
		require.Nil(t, state.LastFailoverErr)
		require.Equal(t, 2, state.SwitchCount)
		require.Equal(t, failover.FailoverContinue, state.Recover(ctx, nil, failover.Recovery{ProviderID: 3}, fail))
		require.Equal(t, failover.FailoverExhausted, state.HandleSelectionExhausted(ctx))
		require.Equal(t, failover.FailoverExhausted, state.Recover(ctx, nil, failover.Recovery{ProviderID: 4}, fail))
		require.False(t, state.BeginFallback())
		require.Equal(t, failover.SingleProviderBackoffDelay, time.Since(started))
	})
}

func TestIndependentFallbackAtSwitchLimit(t *testing.T) {
	state := failover.NewFailoverState[*forwardcore.UpstreamFailoverError](0)
	require.True(t, state.BeginFallback())
	require.False(t, state.BeginFallback())
	require.Equal(t, failover.FailoverExhausted, state.Recover(t.Context(), nil, failover.Recovery{ProviderID: 1}, &forwardcore.UpstreamFailoverError{StatusCode: 502}))
}

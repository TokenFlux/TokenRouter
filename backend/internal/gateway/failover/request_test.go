package failover

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// request_test.go checks the slot lifetime across all standalone request exits.

type requestStub struct {
	events              []string
	cancel              context.CancelFunc
	outcome             error
	panicDuringDispatch bool
}

type heldLeaseStub struct {
	events   []string
	attempts int
	slots    int
	failFor  int
}

func (s *requestStub) SelectRequest(context.Context, map[int64]struct{}, int64) (Attempt[int64], error) {
	s.events = append(s.events, "select")
	return Attempt[int64]{Target: 1, ProviderID: 1, Available: true, PoolRetryLimit: new(int)}, nil
}

func (s *requestStub) AcquireRequest(context.Context, int64) (func(), bool) {
	s.events = append(s.events, "acquire")
	if s.cancel != nil {
		s.cancel()
	}
	return func() { s.events = append(s.events, "release") }, true
}

func (s *requestStub) ExchangeRequest(context.Context, int64) error {
	s.events = append(s.events, "exchange")
	if s.panicDuringDispatch {
		panic("upstream panic")
	}
	return s.outcome
}

func (s *requestStub) FinishRequest(_ context.Context, _ int64, err error) (*FailureInfo, error) {
	s.events = append(s.events, "finish")
	return nil, err
}

func TestStandaloneAttemptReleasesBeforeFinish(t *testing.T) {
	for _, failure := range []error{nil, errors.New("terminal")} {
		s := &requestStub{outcome: failure}
		require.ErrorIs(t, RunRequest(t.Context(), 1, s), failure)
		require.Equal(t, []string{"select", "acquire", "exchange", "release", "finish"}, s.events)
	}
}

func TestStandaloneAttemptCanceledDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &requestStub{cancel: cancel}
	require.ErrorIs(t, RunRequest(ctx, 1, s), context.Canceled)
	require.Equal(t, []string{"select", "acquire", "release"}, s.events)
}

func TestStandaloneAttemptPanicReleasesOnce(t *testing.T) {
	s := &requestStub{panicDuringDispatch: true}
	require.PanicsWithValue(t, "upstream panic", func() { _ = RunRequest(t.Context(), 1, s) })
	require.Equal(t, []string{"select", "acquire", "exchange", "release"}, s.events)
}

func (s *heldLeaseStub) SelectRequest(context.Context, map[int64]struct{}, int64) (Attempt[int64], error) {
	s.events = append(s.events, "select")
	return Attempt[int64]{Target: 1, ProviderID: 1, Available: true}, nil
}

func (s *heldLeaseStub) AcquireRequest(context.Context, int64) (func(), bool) {
	s.events = append(s.events, "acquire")
	s.slots++
	return func() {
		s.slots--
		s.events = append(s.events, "release")
	}, true
}

func (s *heldLeaseStub) ExchangeRequest(context.Context, int64) error {
	s.attempts++
	s.events = append(s.events, "exchange")
	if s.attempts <= s.failFor {
		return errors.New("busy")
	}
	return nil
}

func (s *heldLeaseStub) ClassifyRequest(_ int64, err error) (*FailureInfo, int, error) {
	if err == nil {
		return nil, 0, nil
	}
	return &FailureInfo{RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: 1}, 2, err
}

func (s *heldLeaseStub) FinishRequest(_ context.Context, _ int64, err error) (*FailureInfo, error) {
	if s.slots != 0 {
		s.events = append(s.events, "finish_while_held")
	} else {
		s.events = append(s.events, "finish")
	}
	return nil, err
}

func TestHoldSlotAcrossRetryReleasesBeforeFinish(t *testing.T) {
	s := &heldLeaseStub{failFor: 1}
	err := RunRequestWithOptions(t.Context(), 0, RequestOptions{HoldSlotAcrossRetry: true}, s)
	require.NoError(t, err)
	require.Equal(t, []string{"select", "acquire", "exchange", "exchange", "release", "finish"}, s.events)
	require.Zero(t, s.slots)
}

package billing

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

// cost_hold_lifecycle_test.go controls the lifetime of coalesced grant reads.

type blockedGrants struct {
	UserSubscriptionRepository
	started chan int64
	resume  chan struct{}
}

func (r *blockedGrants) ListActiveByUserID(ctx context.Context, user int64) ([]UserSubscription, error) {
	r.started <- user
	select {
	case <-r.resume:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *blockedGrants) GetByID(_ context.Context, id int64) (*UserSubscription, error) {
	r.started <- id
	<-r.resume
	return &UserSubscription{ID: id, UserID: 7, Plan: &SubscriptionPlan{}}, nil
}

func TestFundingRefreshSharesOnlySameGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &blockedGrants{started: make(chan int64, 32), resume: make(chan struct{})}
		m := NewCostHoldManager(nil, nil, 0, nil)
		m.index.subs = NewSubscriptionService(nil, repo, nil)
		payer := &payerHolds{}
		done := make(chan error, 32)
		read := func(ctx context.Context, group, preferred int64) {
			req := CostHoldRequest{PayerID: 7, GroupID: group, BillingMode: APIKeyBillingModeAuto}
			if preferred != 0 {
				req.BillingMode = APIKeyBillingModeSubscription
				req.Subscription = &UserSubscription{ID: preferred}
			}
			go func() { done <- m.refreshFunding(ctx, payer, &req) }()
		}
		first, cancel := context.WithCancel(t.Context())
		read(first, 1, 0)
		require.Equal(t, int64(7), <-repo.started)
		for range 12 {
			read(t.Context(), 1, 0)
		}
		read(t.Context(), 2, 0)
		read(t.Context(), 1, 21)
		read(t.Context(), 1, 22)
		synctest.Wait()
		require.Len(t, repo.started, 3)
		cancel()
		synctest.Wait()
		require.Len(t, done, 1)
		require.ErrorIs(t, <-done, ErrBillingServiceUnavailable)
		close(repo.resume)
		for range 15 {
			require.NoError(t, <-done)
		}
	})
}

func TestCancelledRefreshCannotSupplyLaterPayment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &blockedGrants{started: make(chan int64, 4), resume: make(chan struct{})}
		m := NewCostHoldManager(nil, nil, 0, nil)
		m.index.subs = NewSubscriptionService(nil, repo, nil)
		p := &payerHolds{}
		req := CostHoldRequest{PayerID: 7, GroupID: 1, BillingMode: APIKeyBillingModeAuto}
		read := func(ctx context.Context) <-chan error {
			ch := make(chan error, 1)
			go func() { copy := req; ch <- m.refreshFunding(ctx, p, &copy) }()
			return ch
		}
		ctx, cancel := context.WithCancel(t.Context())
		old := read(ctx)
		require.Equal(t, int64(7), <-repo.started)
		cancel()
		require.ErrorIs(t, <-old, ErrBillingServiceUnavailable)
		m.changed(p, false)
		next := read(t.Context())
		synctest.Wait()
		require.Len(t, repo.started, 1)
		close(repo.resume)
		require.NoError(t, <-next)
	})
}

package billing

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

// funds_test.go verifies the handoff of committed subscription payments.

type releaseRecorder struct {
	*renewalStore
	batches [][]HoldIdentity
}

func (r *releaseRecorder) ReleaseOwned(_ context.Context, ids ...HoldIdentity) error {
	r.batches = append(r.batches, ids)
	return nil
}

// TestCoveredPaymentsPublishTogether forces callers to meet behind an
// admission. Only confirmed leases are retired. The failed payer retains
// its own callback and the next wave must observe the invalidation.
func TestCoveredPaymentsPublishTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &releaseRecorder{renewalStore: &renewalStore{memoryCostHoldStore: newMemoryCostHoldStore()}}
		m := NewCostHoldManager(store, nil, 0, nil)
		ctx := t.Context()
		p, leave, err := m.enterAdmission(ctx, 7)
		require.NoError(t, err)
		requests := []string{"paid-a", "paid-b", "duplicate", "unknown"}
		for _, id := range requests {
			a := &holdIntent{request: id, payer: 7}
			a.add("s:1", CostHoldReserveResult{Owner: id, Reserved: 1}, 1, 1)
			m.publish(ctx, p, a)
		}
		done := make(chan struct{}, len(requests))
		for _, id := range requests {
			go func() {
				var err error
				if id == "unknown" {
					err = errors.New("uncertain")
				}
				m.publishPayments(ctx, p, id, &UsageBillingApplyResult{Applied: id != "duplicate" && err == nil}, err)
				done <- struct{}{}
			}()
		}
		synctest.Wait()
		require.Empty(t, done)
		require.Empty(t, store.batches)
		leave()
		for range requests {
			<-done
		}
		require.Equal(t, uint64(1), p.version)
		require.Len(t, p.entries, 1)
		require.Contains(t, p.entries, "unknown")
		require.Nil(t, p.publication)
		require.Len(t, store.batches, 1)
		var owners []string
		for _, id := range store.batches[0] {
			owners = append(owners, id.Owner)
		}
		require.ElementsMatch(t, requests[:3], owners)
	})
}

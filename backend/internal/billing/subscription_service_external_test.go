package billing_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// subscription_service_external_test.go checks how plan group labels are resolved for
// subscriber-facing views. A stored plan can name a group that was deleted after the plan was
// saved, and reading a group can also fail temporarily, so the display distinguishes a
// confirmed absence from an undetermined read.

// groupDisplayReader answers group label reads from configured per-identity results so a
// scenario can mix resolved, missing, and failing identities in one enrichment call.
type groupDisplayReader struct {
	// names holds labels for identities that resolve successfully.
	names map[int64]string
	// errs holds a failure for an identity; a missing entry with no name reports absence.
	errs map[int64]error
}

// emptyGroupDisplayReader reports success without a row for every identity.
type emptyGroupDisplayReader struct{}

// countedGroupDisplayReader wraps groupDisplayReader and counts GetByIDLite calls per ID.
type countedGroupDisplayReader struct {
	inner groupDisplayReader // underlying group display fixture
	calls map[int64]int      // GetByIDLite call counts by group ID
}

// flakyGroupDisplayReader fails the first lookup for transientID and succeeds
// on subsequent calls so enrichment retry behavior can be verified.
type flakyGroupDisplayReader struct {
	transientID int64         // group ID failing on its first GetByIDLite call
	calls       map[int64]int // observed GetByIDLite call counts by group ID
}

// GetByIDLite returns the configured label or failure for id, reporting a not-found error
// for an identity that has neither.
func (r groupDisplayReader) GetByIDLite(_ context.Context, id int64) (*billing.SubscriptionPlanGroup, error) {
	if err, ok := r.errs[id]; ok {
		return nil, err
	}
	if name, ok := r.names[id]; ok {
		return &billing.SubscriptionPlanGroup{ID: id, Name: name}, nil
	}
	return nil, apperror.NotFound("GROUP_NOT_FOUND", "group not found")
}

// TestEnrichSubscriptionPlanGroupsDropsDeletedGroup gives a restricted plan that names a
// resolved group and a deleted one. The deleted identity must leave the display list so no
// subscriber sees a bare identifier for a group they cannot reach.
func TestEnrichSubscriptionPlanGroupsDropsDeletedGroup(t *testing.T) {
	reader := groupDisplayReader{names: map[int64]string{21: "Claude(kiro)"}}
	service := billing.NewSubscriptionService(reader, nil, nil)
	items := []billing.UserSubscription{{Plan: &billing.SubscriptionPlan{
		ID:       7,
		GroupIDs: []int64{15, 21},
	}}}

	service.EnrichSubscriptionPlanGroups(context.Background(), items)

	require.Equal(t, []billing.SubscriptionPlanGroup{{ID: 21, Name: "Claude(kiro)"}}, items[0].Plan.ApplicableGroups)
	require.True(t, items[0].Plan.GroupsRestricted, "a nonempty stored selection still marks the plan restricted")
}

// TestEnrichSubscriptionPlanGroupsKeepsUnreadableGroup gives a restricted plan whose group
// read fails with a storage error. The identity must keep its place with an empty label,
// because a failed read leaves the group's existence undetermined.
func TestEnrichSubscriptionPlanGroupsKeepsUnreadableGroup(t *testing.T) {
	reader := groupDisplayReader{errs: map[int64]error{15: errors.New("connection refused")}}
	service := billing.NewSubscriptionService(reader, nil, nil)
	items := []billing.UserSubscription{{Plan: &billing.SubscriptionPlan{
		ID:       7,
		GroupIDs: []int64{15},
	}}}

	service.EnrichSubscriptionPlanGroups(context.Background(), items)

	require.Equal(t, []billing.SubscriptionPlanGroup{{ID: 15}}, items[0].Plan.ApplicableGroups)
}

// TestEnrichSubscriptionPlanGroupsKeepsAbsentRow gives a reader that reports success with no
// row. An empty result does not confirm deletion, so the identity stays in the display with
// an empty label.
func TestEnrichSubscriptionPlanGroupsKeepsAbsentRow(t *testing.T) {
	service := billing.NewSubscriptionService(emptyGroupDisplayReader{}, nil, nil)
	items := []billing.UserSubscription{{Plan: &billing.SubscriptionPlan{
		ID:       7,
		GroupIDs: []int64{15},
	}}}

	service.EnrichSubscriptionPlanGroups(context.Background(), items)

	require.Equal(t, []billing.SubscriptionPlanGroup{{ID: 15}}, items[0].Plan.ApplicableGroups)
}

// GetByIDLite returns no row and no error, matching a reader that cannot supply the group.
func (emptyGroupDisplayReader) GetByIDLite(context.Context, int64) (*billing.SubscriptionPlanGroup, error) {
	return nil, nil
}

// GetByIDLite increments the per-group counter and delegates to inner.
func (r *countedGroupDisplayReader) GetByIDLite(ctx context.Context, id int64) (*billing.SubscriptionPlanGroup, error) {
	if r.calls == nil {
		r.calls = make(map[int64]int)
	}
	r.calls[id]++
	return r.inner.GetByIDLite(ctx, id)
}

// TestEnrichSubscriptionPlanGroupsDeduplicatesAcrossSubscriptions enriches
// multiple subscriptions naming overlapping resolved, missing, and unreadable
// group IDs. Resolved and not-found lookups are cached at one query per ID,
// while transient lookup errors retry on later subscriptions and preserve order.
func TestEnrichSubscriptionPlanGroupsDeduplicatesAcrossSubscriptions(t *testing.T) {
	reader := &countedGroupDisplayReader{
		inner: groupDisplayReader{
			names: map[int64]string{10: "OpenAI", 30: "Claude"},
			errs:  map[int64]error{20: errors.New("temporary db timeout")},
		},
	}
	service := billing.NewSubscriptionService(reader, nil, nil)
	items := []billing.UserSubscription{
		{Plan: &billing.SubscriptionPlan{ID: 1, GroupIDs: []int64{30, 15, 20, 10}}},
		{Plan: &billing.SubscriptionPlan{ID: 2, GroupIDs: []int64{10, 20, 15, 30}}},
	}

	service.EnrichSubscriptionPlanGroups(context.Background(), items)

	require.Equal(t, map[int64]int{10: 1, 15: 1, 20: 2, 30: 1}, reader.calls)
	require.Equal(t, []billing.SubscriptionPlanGroup{
		{ID: 30, Name: "Claude"},
		{ID: 20},
		{ID: 10, Name: "OpenAI"},
	}, items[0].Plan.ApplicableGroups)
	require.Equal(t, []billing.SubscriptionPlanGroup{
		{ID: 10, Name: "OpenAI"},
		{ID: 20},
		{ID: 30, Name: "Claude"},
	}, items[1].Plan.ApplicableGroups)
}

// GetByIDLite fails once for transientID with a timeout error and returns the
// resolved label on the retry call.
func (r *flakyGroupDisplayReader) GetByIDLite(_ context.Context, id int64) (*billing.SubscriptionPlanGroup, error) {
	if r.calls == nil {
		r.calls = make(map[int64]int)
	}
	r.calls[id]++
	if id == r.transientID && r.calls[id] == 1 {
		return nil, errors.New("temporary db timeout")
	}
	return &billing.SubscriptionPlanGroup{ID: id, Name: "Recovered Group"}, nil
}

// TestEnrichSubscriptionPlanGroupsRetriesTransientGroupLookupError verifies
// that a transient read error on the first subscription's group lookup is not
// cached across later subscriptions referencing that same group ID.
func TestEnrichSubscriptionPlanGroupsRetriesTransientGroupLookupError(t *testing.T) {
	reader := &flakyGroupDisplayReader{transientID: 20}
	service := billing.NewSubscriptionService(reader, nil, nil)
	items := []billing.UserSubscription{
		{Plan: &billing.SubscriptionPlan{ID: 1, GroupIDs: []int64{20}}},
		{Plan: &billing.SubscriptionPlan{ID: 2, GroupIDs: []int64{20}}},
	}

	service.EnrichSubscriptionPlanGroups(context.Background(), items)

	require.Equal(t, map[int64]int{20: 2}, reader.calls)
	require.Equal(t, []billing.SubscriptionPlanGroup{{ID: 20}}, items[0].Plan.ApplicableGroups)
	require.Equal(t, []billing.SubscriptionPlanGroup{{ID: 20, Name: "Recovered Group"}}, items[1].Plan.ApplicableGroups)
}

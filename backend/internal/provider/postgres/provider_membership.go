package postgres

import (
	"context"
	"errors"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	dbgroup "github.com/TokenFlux/TokenRouter/ent/group"
	dbprovider "github.com/TokenFlux/TokenRouter/ent/provider"
	dbprovidergroup "github.com/TokenFlux/TokenRouter/ent/providergroup"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// provider_membership.go deletes providers and replaces their group
// memberships through transaction-aware storage operations. Provider deletion
// removes group memberships and scheduled plans while Ent's normal delete hook
// retains the provider with a deletion timestamp. Membership replacement
// deletes old links, inserts the supplied set, and writes the scheduler outbox
// event through the same transaction client, keeping the database's
// relationship changes and invalidation notification atomic.
//
// BindGroups participates in an Ent transaction carried by ctx or opens its own
// local transaction, calling afterChange after a local commit (and leaving
// commit and synchronization to the outer owner when ctx carries a
// transaction). Clearing nonempty memberships emits ProviderGroupsChanged for
// all removed group IDs and triggers afterChange; replacing empty with empty is
// a no-op.

var _ acctcore.ConfigurationGroupWriter = (*ProviderStore)(nil)

// Delete removes a provider's memberships and scheduled plans before running
// Ent's provider delete operation. Normal contexts use SoftDeleteMixin to
// retain the provider row; the group IDs used for notification are read
// before opening the local transaction.
//
// A locally opened transaction commits those changes before removing the
// snapshot and attempting its event. ErrTxStarted reuses the store's
// transaction-bound client, so the outer caller owns commit while immediate
// callbacks still run here. Notification errors are observed after the
// deletion operations; an absent provider can still complete those cleanup
// steps.
func (r *ProviderStore) Delete(ctx context.Context, id int64) error {
	groupIDs, err := r.LoadProviderGroupIDs(ctx, id)
	if err != nil {
		return err
	}
	// Remove links and scheduled plans before the Ent delete hook records deletion;
	// a local rollback leaves the prior links, plans, and provider state in place.
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}

	var txClient *dbent.Client
	if err == nil {
		// Roll back locally owned deletion when removing plans or recording the
		// provider deletion fails, keeping the earlier membership cleanup from
		// committing alone.
		defer func() { _ = tx.Rollback() }()
		txClient = tx.Client()
	} else {
		// The outer owner supplies this transactional client and decides whether
		// link removal, scheduled-plan deletion, and the retained provider
		// delete commit.
		txClient = r.client
	}

	if _, err := txClient.ProviderGroup.Delete().Where(dbprovidergroup.ProviderIDEQ(id)).Exec(ctx); err != nil {
		return err
	}
	if _, err := txClient.ExecContext(ctx, "DELETE FROM scheduled_test_plans WHERE provider_id = $1", id); err != nil {
		return err
	}
	if _, err := txClient.Provider.Delete().Where(dbprovider.IDEQ(id)).Exec(ctx); err != nil {
		return err
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	// Snapshot removal follows a locally owned commit; an outer transactional
	// store still reaches this callback before its caller decides
	// transaction completion.
	r.dropSnapshot(ctx, id)
	// Notify former groups after deletion so their buckets can remove the provider;
	// event errors are observed after the deletion operations have already succeeded.
	if err := r.enqueue(ctx, r.sql, ProviderChanged, &id, nil, r.groupPayload(groupIDs)); err != nil {
		r.observe("[SchedulerOutbox] enqueue provider delete failed: provider=%d err=%v", id, err)
	}
	return nil
}

// AddToGroup saves one provider/group membership and then attempts its
// affected-group event. Existing-pair or other save errors are returned
// directly; event failures are observed after the association save, and this
// method performs no immediate snapshot callback. The supplied store handles
// determine transaction completion and durability.
func (r *ProviderStore) AddToGroup(ctx context.Context, providerID, groupID int64) error {
	_, err := r.client.ProviderGroup.Create().
		SetProviderID(providerID).
		SetGroupID(groupID).
		Save(ctx)
	if err != nil {
		return err
	}
	payload := r.groupPayload([]int64{groupID})
	// Notify the affected group after its association save so the scheduler can
	// rebuild that bucket; event errors are observed while the handles
	// retain transaction ownership.
	if err := r.enqueue(ctx, r.sql, ProviderGroupsChanged, &providerID, nil, payload); err != nil {
		r.observe("[SchedulerOutbox] enqueue add to group failed: provider=%d group=%d err=%v", providerID, groupID, err)
	}
	return nil
}

// RemoveFromGroup deletes the matching membership pair and then attempts an
// affected-group event. A missing pair succeeds, event failures are logged
// after the delete, and the supplied store connections determine transaction
// ownership.
func (r *ProviderStore) RemoveFromGroup(ctx context.Context, providerID, groupID int64) error {
	_, err := r.client.ProviderGroup.Delete().
		Where(
			dbprovidergroup.ProviderIDEQ(providerID),
			dbprovidergroup.GroupIDEQ(groupID),
		).
		Exec(ctx)
	if err != nil {
		return err
	}
	payload := r.groupPayload([]int64{groupID})
	// Removing a pair can also match nothing; still notify its group so the
	// scheduler can reconcile a cached membership, observing event errors separately.
	if err := r.enqueue(ctx, r.sql, ProviderGroupsChanged, &providerID, nil, payload); err != nil {
		r.observe("[SchedulerOutbox] enqueue remove from group failed: provider=%d group=%d err=%v", providerID, groupID, err)
	}
	return nil
}

// GetGroups returns converted groups currently linked to the requested
// provider ID.
func (r *ProviderStore) GetGroups(ctx context.Context, providerID int64) ([]accessview.GroupConfig, error) {
	groups, err := r.client.Group.Query().
		Where(
			dbgroup.HasProvidersWith(dbprovider.IDEQ(providerID)),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}

	outGroups := make([]accessview.GroupConfig, 0, len(groups))
	for i := range groups {
		outGroups = append(outGroups, *r.options.Group(groups[i]))
	}
	return outGroups, nil
}

// UpdateConfigurationWithGroups merges declared configuration fields and
// replaces provider group memberships inside one Ent transaction together with
// their scheduler outbox events. Nil value succeeds immediately.
//
// A transaction already carried by ctx is reused and leaves commit and
// immediate snapshot synchronization to its owner. When this method opens its
// own transaction, any failure in configuration update, membership replacement,
// or outbox enqueue rolls back the entire transaction; on commit, afterChange
// runs once with the caller's base context.
func (r *ProviderStore) UpdateConfigurationWithGroups(ctx context.Context, value *acctcore.Record, change acctcore.ConfigurationChange, groupIDs []int64) error {
	if value == nil {
		return nil
	}
	baseCtx := ctx
	contextTx := dbent.TxFromContext(ctx)
	var tx *dbent.Tx
	if contextTx == nil {
		var err error
		tx, err = r.client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return err
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			ctx = dbent.NewTxContext(ctx, tx)
		}
	}
	if err := r.UpdateConfiguration(ctx, value, change); err != nil {
		return err
	}
	if err := r.BindGroups(ctx, value.ID, groupIDs); err != nil {
		return err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
		r.afterChange(baseCtx, value.ID)
	}
	return nil
}

// BindGroups replaces all memberships for providerID and writes its
// ProviderGroupsChanged scheduler outbox event through one Ent transaction
// client. A transaction in ctx is reused; otherwise a local transaction is
// opened (or a transaction-bound store client is reused on ErrTxStarted).
//
// Existing group IDs are read inside the selected transaction. When both
// existing and requested lists are empty, no delete, outbox event, or
// afterChange callback occurs. Otherwise the union of former and requested
// group IDs (including clearing all memberships to empty) is enqueued on the
// transaction client before commit, so an outbox failure rolls back a locally
// owned transaction. When ctx does not carry an outer transaction, afterChange
// runs after commit with the caller's base context.
func (r *ProviderStore) BindGroups(ctx context.Context, providerID int64, groupIDs []int64) error {
	baseCtx := ctx
	contextTx := dbent.TxFromContext(ctx)
	txClient := r.client
	var tx *dbent.Tx
	if contextTx != nil {
		txClient = contextTx.Client()
	} else {
		var err error
		tx, err = r.client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return err
		}
		if tx != nil {
			// Roll back membership deletions, inserts, and outbox writes together
			// when any step in this locally owned transaction fails.
			defer func() { _ = tx.Rollback() }()
			ctx = dbent.NewTxContext(ctx, tx)
			txClient = tx.Client()
		}
	}

	existingGroupIDs, err := loadProviderGroupIDs(ctx, txClient, providerID)
	if err != nil {
		return err
	}
	if len(existingGroupIDs) == 0 && len(groupIDs) == 0 {
		if tx != nil {
			return tx.Commit()
		}
		return nil
	}

	if _, err := txClient.ProviderGroup.Delete().Where(dbprovidergroup.ProviderIDEQ(providerID)).Exec(ctx); err != nil {
		return err
	}

	if len(groupIDs) > 0 {
		builders := make([]*dbent.ProviderGroupCreate, 0, len(groupIDs))
		for _, groupID := range groupIDs {
			builders = append(builders, txClient.ProviderGroup.Create().
				SetProviderID(providerID).
				SetGroupID(groupID),
			)
		}
		if _, err := txClient.ProviderGroup.CreateBulk(builders...).Save(ctx); err != nil {
			return err
		}
	}

	// Include both former and selected groups so the event consumer can rebuild
	// buckets that lost this provider (including when clearing all bindings) as
	// well as buckets that gained it.
	payload := r.groupPayload(MergeGroupIDs(existingGroupIDs, groupIDs))
	if err := r.enqueue(ctx, txClient, ProviderGroupsChanged, &providerID, nil, payload); err != nil {
		return err
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if contextTx == nil {
		r.afterChange(baseCtx, providerID)
	}
	return nil
}

// LoadProviderGroupIDs returns stored membership group IDs for one provider
// ID, participating in any Ent transaction carried by ctx.
func (r *ProviderStore) LoadProviderGroupIDs(ctx context.Context, providerID int64) ([]int64, error) {
	return loadProviderGroupIDs(ctx, clientFromContext(ctx, r.client), providerID)
}

func loadProviderGroupIDs(ctx context.Context, client *dbent.Client, providerID int64) ([]int64, error) {
	entries, err := client.ProviderGroup.
		Query().
		Where(dbprovidergroup.ProviderIDEQ(providerID)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.GroupID)
	}
	return ids, nil
}

// MergeGroupIDs returns positive unique IDs from a followed by b. First
// occurrences determine output order, zero and negative values are omitted,
// and the new slice can be changed independently of either input slice.
func MergeGroupIDs(a []int64, b []int64) []int64 {
	seen := make(map[int64]struct{}, len(a)+len(b))
	out := make([]int64, 0, len(a)+len(b))
	for _, id := range a {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, id := range b {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

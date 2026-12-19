package postgres

import (
	"context"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// refresh_cooldown.go conditionally clears a refresh cooldown when its
// deadline, reason, and authentication identity still match. The conditional
// SQL update leaves a newer pause intact, then a successful clear attempts an
// outbox event and invokes configured snapshot synchronization.
//
// Failure to enqueue the event is logged after the health update rather than returned as
// a failed clear. Post actions use the true result to clear their local pause
// before later scheduler publication.

// ClearRefreshCooldownIfUnchanged clears the deadline and reason for the exact
// observed identity and window. A comparison miss returns false and leaves a
// newer pause untouched; serialization and SQL failures return errors.
//
// After a matched update, outbox enqueueing is attempted and errors are logged,
// then afterChange invokes configured snapshot synchronization. The health write
// and this notification are separate operations, so an enqueue failure still
// returns true. Callers use that result to update their local health fields
// before publishing any exchanged record.
func (r *ProviderStore) ClearRefreshCooldownIfUnchanged(ctx context.Context, v provider.RefreshCooldownVersion) (bool, error) {
	where, args, err := usageObservationPredicate(provider.UsageObservationVersion{CredentialVersion: v.CredentialVersion}, 4, false)
	if err != nil {
		return false, err
	}
	values := []any{v.ID, v.Until, v.Reason}
	values = append(values, args...)
	return r.runStateUpdateWithOutbox(ctx, v.ID, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `UPDATE providers SET temp_unschedulable_until=NULL,temp_unschedulable_reason=NULL,version=version+1,updated_at=NOW()
 WHERE id=$1 AND deleted_at IS NULL AND temp_unschedulable_until IS NOT DISTINCT FROM $2 AND COALESCE(temp_unschedulable_reason,'')=$3 AND `+where, values...)
	})
}

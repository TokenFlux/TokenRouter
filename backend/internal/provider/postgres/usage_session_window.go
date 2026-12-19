package postgres

import (
	"context"
	"time"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// usage_session_window.go conditionally saves the session-window end
// discovered by an Anthropic usage query. Anthropic usage queries can discover
// a new session-window end while another request updates the same provider.
// The conditional write compares both credential identity and the previously
// observed end, so it applies only to the version used for that usage result.
//
// The matching SQL update precedes a separate best-effort scheduling event.
// Event failure is logged after the state change, and this path relies on
// outbox propagation rather than immediate snapshot synchronization. An
// unapplied result reports that the row disappeared or its identity or window
// changed before persistence.

// UpdateUsageSessionWindowEndIfUnchanged writes end while both the usage
// identity and observed session-window end still match. Nullable comparisons
// distinguish an unset window from a previously recorded end, and a missing
// or superseded row returns false.
//
// The matching state statement precedes a separate scheduler event through
// r.sql. An event error is observed after the window update and does not fail
// the method. A caller-supplied transaction remains uncommitted here and can
// be aborted by an outbox database error. This path relies on outbox
// propagation; callers use the applied result to distinguish the matched
// statement from an obsolete observation and still resolve transaction completion.
func (r *ProviderStore) UpdateUsageSessionWindowEndIfUnchanged(ctx context.Context, v provider.UsageObservationVersion, observed *time.Time, end time.Time) (bool, error) {
	where, values, err := usageObservationPredicate(v, 5, false)
	if err != nil {
		return false, err
	}
	args := []any{v.ID, end, observed, r.options.Now()}
	args = append(args, values...)
	return r.runStateUpdateWithOutbox(ctx, v.ID, stateSyncNone, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, "UPDATE providers SET session_window_end=$2,version=version+1,updated_at=$4 WHERE id=$1 AND deleted_at IS NULL AND session_window_end IS NOT DISTINCT FROM $3 AND "+where, args...)
	})
}

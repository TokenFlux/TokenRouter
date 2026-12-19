package postgres

import (
	"context"
	"encoding/json"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// usage_recovery.go restores active status after a successful usage query when
// the failed identity and error message still match. The single update
// compares complete credentials and proxy identity, allowing a concurrent
// reauthorization or administrator edit to retain its newer state.
//
// Recovery sets active status and clears the message but retains the
// scheduling switch and other health windows. A separate scheduling event is
// attempted after the state update, followed by immediate snapshot
// synchronization. A caller-supplied transaction keeps its completion
// responsibility and can fail after an outbox database error. Missing,
// deleted, or changed rows return an unapplied result so the caller can leave
// its old observation unused.

// ClearUsageErrorIfUnchanged restores active status and an empty message when
// the observed error identity still matches. Observed status must be error;
// complete credentials, proxy, platform, type, and error text are compared,
// and a missing or changed row returns false.
//
// The update retains the scheduling switch and other health windows. Its
// outbox attempt uses the configured executor after the state statement, and
// errors from that attempt are observed after the write. Matching recovery
// attempts snapshot synchronization before returning true. A supplied SQL
// transaction still needs its caller's completion and can be aborted by a
// database error; other health windows keep their own eligibility rules.
func (r *ProviderStore) ClearUsageErrorIfUnchanged(ctx context.Context, v provider.UsageRecoveryVersion) (bool, error) {
	if v.Status != provider.StatusError {
		return false, nil
	}
	credentials := v.Credentials
	if credentials == nil {
		credentials = map[string]any{}
	}
	payload, err := json.Marshal(credentials)
	if err != nil {
		return false, err
	}
	where := `id=$1 AND deleted_at IS NULL AND platform=$2 AND type=$3 AND status=$4 AND credentials=$5::jsonb AND proxy_id IS NOT DISTINCT FROM $6 AND error_message=$7`
	args := []any{v.ID, v.Platform, v.Type, v.Status, string(payload), v.ProxyID, v.ErrorMessage, provider.StatusActive, r.options.Now()}
	where, args = appendExpectedVersionClause(where, args, "version", v.Version)
	return r.runStateUpdateWithOutbox(ctx, v.ID, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `UPDATE providers SET status=$8,error_message='',version=version+1,updated_at=$9 WHERE `+where, args...)
	})
}

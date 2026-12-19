package postgres

import (
	"context"
	"encoding/json"
	"errors"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// refresh_failure.go applies background refresh failures to the matching
// authentication state and clears Antigravity refresh requests. Background
// failure handling compares the complete attempted authentication state before
// changing persistent health. One SQL statement locks the candidate and
// chooses permanent rejection or a longer temporary pause, returning
// identity-match and actual-change results separately so an already longer
// pause still counts as a handled failure.
//
// Only an actual health change triggers outbox and snapshot notifications, and
// an outbox error is logged after that write. Clearing Antigravity's one-time
// request uses a different path: CredentialRefreshStore keeps its identity
// lock while UpdateExtra merges the clearing fields in the same transaction.
// An owned successful commit precedes snapshot synchronization in that path.

// ApplyOAuthRefreshFailure records permanent rejection or extends a cooldown
// when the attempted identity and schedulable value still match. Nil expected
// credentials compare as an empty object, and an unknown action returns an
// error.
//
// The SQL result distinguishes a matching candidate from a changed row. A
// matching equal or longer cooldown returns true without shortening the pause or
// publishing another update. Actual changes attempt an outbox event and
// invoke configured snapshot synchronization; enqueue failure leaves the
// matching result true. RefreshAttempts can therefore classify the failure
// without installing state for a comparison miss.
func (r *ProviderStore) ApplyOAuthRefreshFailure(ctx context.Context, version provider.RefreshFailureVersion, failure provider.RefreshFailure) (bool, error) {
	payload, err := json.Marshal(version.Credentials)
	if err != nil {
		return false, err
	}
	if version.Credentials == nil {
		payload = []byte(`{}`)
	}
	args := []any{version.ID, version.Platform, version.Type, version.Status, string(payload), version.ProxyID, version.Schedulable, failure.Message}
	var update string
	switch failure.Kind {
	case provider.RefreshFailurePermanent:
		update = `UPDATE providers SET status='error',error_message=$8,schedulable=false,version=version+1,updated_at=$9 WHERE id IN (SELECT id FROM candidate) RETURNING id`
		args = append(args, r.options.Now())
	case provider.RefreshFailureCooldown:
		update = `UPDATE providers SET temp_unschedulable_until=$9,temp_unschedulable_reason=$8,version=version+1,updated_at=NOW() WHERE id IN (SELECT id FROM candidate) AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until<$9) RETURNING id`
		args = append(args, failure.Until)
	default:
		return false, errors.New("unknown OAuth refresh failure action")
	}
	candidateWhere := `id=$1 AND deleted_at IS NULL AND platform=$2 AND type=$3 AND status=$4 AND credentials=$5::jsonb AND proxy_id IS NOT DISTINCT FROM $6 AND schedulable=$7`
	candidateWhere, args = appendExpectedVersionClause(candidateWhere, args, "version", version.Version)
	query := `WITH candidate AS (SELECT id FROM providers WHERE ` + candidateWhere + ` FOR UPDATE), updated AS (` + update + `) SELECT EXISTS(SELECT 1 FROM candidate),EXISTS(SELECT 1 FROM updated)`
	var matched bool
	if _, err := r.runStateUpdateWithOutbox(ctx, version.ID, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		rows, queryErr := exec.QueryContext(txCtx, query, args...)
		if queryErr != nil {
			return false, queryErr
		}
		var changed bool
		if rows.Next() {
			queryErr = rows.Scan(&matched, &changed)
		} else {
			queryErr = rows.Err()
			if queryErr == nil {
				queryErr = errors.New("missing OAuth refresh failure outcome")
			}
		}
		if queryErr == nil {
			queryErr = rows.Err()
		}
		closeErr := rows.Close()
		if queryErr != nil {
			return false, queryErr
		}
		if closeErr != nil {
			return false, closeErr
		}
		return changed, nil
	}); err != nil {
		return false, err
	}
	return matched, nil
}

// ClearAntigravityRefreshRequest clears the flag, reason and timestamp for a
// matching Antigravity OAuth identity. Unsupported platform or type returns
// false before creating any transaction.
//
// CredentialRefreshStore locks the expected identity while UpdateExtra merges
// the clearing fields, so an administrator's new authorization cannot be
// overwritten between comparison and the merge. The same transaction carries
// applicable outbox work, and an owned successful commit triggers afterChange.
// Borrowed transactions leave their final commit and publication to the outer
// owner.
func (r *ProviderStore) ClearAntigravityRefreshRequest(ctx context.Context, version provider.CredentialVersion) (bool, error) {
	if version.Platform != capability.PlatformAntigravity || version.Type != capability.ProviderTypeOAuth {
		return false, nil
	}
	applied, committed, err := (CredentialRefreshStore{Client: r.client, Persist: func(ctx context.Context, id int64, _ map[string]any) error {
		return r.UpdateExtra(ctx, id, provider.ClearedAntigravityRefreshRequest())
	}}).Apply(ctx, version, nil)
	// The Extra update remains protected by the identity transaction through its
	// commit; publish the current provider snapshot only after an owned commit.
	if err == nil && committed {
		r.afterChange(ctx, version.ID)
	}
	return applied, err
}

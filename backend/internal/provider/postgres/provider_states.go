package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	dbprovider "github.com/TokenFlux/TokenRouter/ent/provider"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// provider_states.go writes provider activity, health windows, and scheduling
// switches independently of configuration saves.
// Every state mutation (except high-frequency activity-only last_used_at
// updates) increments providers.version and runs through runStateUpdateWithOutbox
// or runInProviderTx so the UPDATE and its deduplicated scheduler_outbox row
// commit atomically. SetRateLimited monotonically extends rate_limit_reset_at
// by delegating to SetRateLimitedIfLater; ClearError requires status='error';
// ClearAntigravityQuotaScopes triggers post-commit snapshot sync; and
// UpdateSessionWindow emits an outbox row even on status-only writes.

// UpdateLastUsed stores the injected current time for one provider and emits
// its Unix-seconds activity observation. Activity-only writes do not increment
// providers.version so traffic cannot invalidate concurrent CAS operations.
func (r *ProviderStore) UpdateLastUsed(ctx context.Context, id int64) error {
	now := r.options.Now()
	_, err := r.client.Provider.Update().
		Where(dbprovider.IDEQ(id)).
		SetLastUsedAt(now).
		Save(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"last_used": map[string]int64{
			strconv.FormatInt(id, 10): now.Unix(),
		},
	}
	if err := r.enqueue(ctx, r.sql, ProviderLastUsed, &id, nil, payload); err != nil {
		r.observe("[SchedulerOutbox] enqueue last used failed: provider=%d err=%v", id, err)
	}
	return nil
}

// BatchUpdateLastUsed assigns every supplied timestamp to its nondeleted
// provider through one CASE update without incrementing providers.version.
func (r *ProviderStore) BatchUpdateLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	if len(updates) == 0 {
		return nil
	}

	ids := make([]int64, 0, len(updates))
	args := make([]any, 0, len(updates)*2+1)
	var caseSQL strings.Builder
	_, _ = caseSQL.WriteString("UPDATE providers SET last_used_at = CASE id")

	idx := 1
	for id, ts := range updates {
		_, _ = caseSQL.WriteString(" WHEN $" + strconv.Itoa(idx) + " THEN $" + strconv.Itoa(idx+1) + "::timestamptz")
		args = append(args, id, ts)
		ids = append(ids, id)
		idx += 2
	}

	_, _ = caseSQL.WriteString(" END, updated_at = NOW() WHERE id = ANY($" + strconv.Itoa(idx) + ") AND deleted_at IS NULL")
	args = append(args, pq.Array(ids))

	if _, err := r.sql.ExecContext(ctx, caseSQL.String(), args...); err != nil {
		return err
	}
	lastUsedPayload := make(map[string]int64, len(updates))
	for id, ts := range updates {
		lastUsedPayload[strconv.FormatInt(id, 10)] = ts.Unix()
	}
	payload := map[string]any{"last_used": lastUsedPayload}
	if err := r.enqueue(ctx, r.sql, ProviderLastUsed, nil, nil, payload); err != nil {
		r.observe("[SchedulerOutbox] enqueue batch last used failed: err=%v", err)
	}
	return nil
}

// SetError writes error status, the supplied message, schedulable=false, and an
// incremented version together with its outbox row in one transaction.
func (r *ProviderStore) SetError(ctx context.Context, id int64, errorMsg string) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			SetStatus(acctcore.StatusError).
			SetErrorMessage(errorMsg).
			SetSchedulable(false).
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// ClearError transitions a provider from error status to active with an empty
// error message, incrementing version and writing its outbox row in one
// transaction. Non-error rows (including disabled providers) remain unchanged.
func (r *ProviderStore) ClearError(ctx context.Context, id int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id), dbprovider.StatusEQ(acctcore.StatusError)).
			SetStatus(acctcore.StatusActive).
			SetErrorMessage("").
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// SetRateLimited monotonically extends the provider's rate-limit reset deadline
// so concurrent shorter backoff observations never shorten a longer window.
// Call ClearRateLimit to explicitly clear an existing window.
func (r *ProviderStore) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	return r.SetRateLimitedIfLater(ctx, id, resetAt)
}

// SetRateLimitedIfLater extends a stored reset only when resetAt is later or
// the reset is absent, incrementing version and writing its outbox row in one
// transaction. A zero-row result still synchronizes the snapshot after commit
// so callers observe the later window written elsewhere.
func (r *ProviderStore) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	now := r.options.Now()
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommitEvenIfUnchanged, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(
				dbprovider.IDEQ(id),
				dbprovider.Or(
					dbprovider.RateLimitResetAtIsNil(),
					dbprovider.RateLimitResetAtLT(resetAt),
				),
			).
			SetRateLimitedAt(now).
			SetRateLimitResetAt(resetAt).
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// ClearRateLimitIfObserved clears Grok OAuth limit timestamps that still equal
// the observed pair, incrementing version and writing its outbox row in one
// transaction.
func (r *ProviderStore) ClearRateLimitIfObserved(ctx context.Context, id int64, observedLimitedAt, observedResetAt time.Time) (bool, error) {
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommitEvenIfUnchanged, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(
				dbprovider.IDEQ(id),
				dbprovider.PlatformEQ(capability.PlatformGrok),
				dbprovider.TypeEQ(capability.ProviderTypeOAuth),
				dbprovider.RateLimitedAtEQ(observedLimitedAt),
				dbprovider.RateLimitResetAtEQ(observedResetAt),
			).
			ClearRateLimitedAt().
			ClearRateLimitResetAt().
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
}

// SetModelRateLimit replaces one named model/scope entry in Extra, incrementing
// version and writing its outbox row in one transaction. Empty scope succeeds
// without a write; no matching nondeleted row returns ErrProviderNotFound.
func (r *ProviderStore) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	if scope == "" {
		return nil
	}
	now := r.options.Now().UTC()
	payload := map[string]string{
		"rate_limited_at":     now.Format(time.RFC3339),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
	}
	if len(reason) > 0 {
		if value := strings.TrimSpace(reason[0]); value != "" {
			payload["reason"] = value
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	_, err = r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		changed, execErr := execAffectsRow(
			txCtx,
			exec,
			`UPDATE providers SET
				extra = jsonb_set(
					jsonb_set(COALESCE(extra, '{}'::jsonb), '{model_rate_limits}'::text[], COALESCE(extra->'model_rate_limits', '{}'::jsonb), true),
					ARRAY['model_rate_limits', $1]::text[],
					$2::jsonb,
					true
				),
				version = version + 1,
				updated_at = NOW()
			WHERE id = $3 AND deleted_at IS NULL`,
			scope,
			raw,
			id,
		)
		if execErr != nil {
			return false, execErr
		}
		if !changed {
			return false, billing.ErrProviderNotFound
		}
		return true, nil
	})
	return err
}

// SetOverloaded replaces the provider's overload deadline, incrementing
// version and writing its outbox row in one transaction.
func (r *ProviderStore) SetOverloaded(ctx context.Context, id int64, until time.Time) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			SetOverloadUntil(until).
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// SetTempUnschedulable installs a deadline and reason only when the nondeleted
// row has no pause or a strictly earlier deadline, incrementing version and
// writing its outbox row in one transaction.
func (r *ProviderStore) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers
			SET temp_unschedulable_until = $1,
				temp_unschedulable_reason = $2,
				version = version + 1,
				updated_at = NOW()
			WHERE id = $3
				AND deleted_at IS NULL
				AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until < $1)
		`, until, reason, id)
	})
	return err
}

// ClearTempUnschedulable removes the pause deadline and reason from a
// nondeleted provider, incrementing version and writing its outbox row in one
// transaction when matched.
func (r *ProviderStore) ClearTempUnschedulable(ctx context.Context, id int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommitEvenIfUnchanged, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers
			SET temp_unschedulable_until = NULL,
				temp_unschedulable_reason = NULL,
				version = version + 1,
				updated_at = NOW()
			WHERE id = $1
				AND deleted_at IS NULL
		`, id)
	})
	return err
}

// ClearRateLimit removes rate-limit and overload columns, incrementing version
// and writing its outbox row in one transaction.
func (r *ProviderStore) ClearRateLimit(ctx context.Context, id int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			ClearRateLimitedAt().
			ClearRateLimitResetAt().
			ClearOverloadUntil().
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// ClearAntigravityQuotaScopes removes the quota-scope Extra key for the
// nondeleted ID, increments version, writes its outbox row in one transaction,
// and triggers immediate post-commit snapshot synchronization.
func (r *ProviderStore) ClearAntigravityQuotaScopes(ctx context.Context, id int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		changed, execErr := execAffectsRow(
			txCtx,
			exec,
			"UPDATE providers SET extra = COALESCE(extra, '{}'::jsonb) - 'antigravity_quota_scopes', version = version + 1, updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
			id,
		)
		if execErr != nil {
			return false, execErr
		}
		if !changed {
			return false, billing.ErrProviderNotFound
		}
		return true, nil
	})
	return err
}

// ClearModelRateLimits removes the model-limit Extra key for the nondeleted
// ID, increments version, writes its outbox row in one transaction, and
// triggers immediate post-commit snapshot synchronization.
func (r *ProviderStore) ClearModelRateLimits(ctx context.Context, id int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		changed, execErr := execAffectsRow(
			txCtx,
			exec,
			"UPDATE providers SET extra = COALESCE(extra, '{}'::jsonb) - 'model_rate_limits', version = version + 1, updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
			id,
		)
		if execErr != nil {
			return false, execErr
		}
		if !changed {
			return false, billing.ErrProviderNotFound
		}
		return true, nil
	})
	return err
}

// UpdateSessionWindow writes status and any nonnil window timestamps,
// increments version, and writes a ProviderChanged outbox row in the same
// transaction (including status-only updates where start and end are nil,
// because SessionWindowStatus is stored in scheduler snapshots).
func (r *ProviderStore) UpdateSessionWindow(ctx context.Context, id int64, start, end *time.Time, status string) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncNone, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		builder := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			SetSessionWindowStatus(status).
			AddVersion(1)
		if start != nil {
			builder.SetSessionWindowStart(*start)
		}
		if end != nil {
			builder.SetSessionWindowEnd(*end)
		}
		updated, saveErr := builder.Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// UpdateSessionWindowEnd replaces the stored session-window end, increments
// version, and writes its outbox row in one transaction.
func (r *ProviderStore) UpdateSessionWindowEnd(ctx context.Context, id int64, end time.Time) error {
	_, err := r.runStateUpdateWithOutbox(ctx, id, stateSyncNone, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			SetSessionWindowEnd(end).
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// SetSchedulable writes the manual scheduling switch, increments version, and
// writes its outbox row in one transaction. Disabling also synchronizes the
// current snapshot immediately after commit.
func (r *ProviderStore) SetSchedulable(ctx context.Context, id int64, schedulable bool) error {
	syncMode := stateSyncNone
	if !schedulable {
		syncMode = stateSyncAfterCommit
	}
	_, err := r.runStateUpdateWithOutbox(ctx, id, syncMode, func(txCtx context.Context, client *dbent.Client, _ postgresinfra.Executor) (bool, error) {
		updated, saveErr := client.Provider.Update().
			Where(dbprovider.IDEQ(id)).
			SetSchedulable(schedulable).
			AddVersion(1).
			Save(txCtx)
		return updated > 0, saveErr
	})
	return err
}

// AutoPauseExpiredProviders disables nondeleted, currently schedulable rows
// with auto-pause enabled and expiry at or before now, incrementing version
// and writing a single ProviderBulkChanged outbox row in the same transaction.
func (r *ProviderStore) AutoPauseExpiredProviders(ctx context.Context, now time.Time) (int64, error) {
	var count int64
	_, err := r.runInProviderTx(ctx, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) error {
		rows, queryErr := exec.QueryContext(txCtx, `
			UPDATE providers
			SET schedulable = FALSE,
				version = version + 1,
				updated_at = NOW()
			WHERE deleted_at IS NULL
				AND schedulable = TRUE
				AND auto_pause_on_expired = TRUE
				AND expires_at IS NOT NULL
				AND expires_at <= $1
			RETURNING id
		`, now)
		if queryErr != nil {
			return queryErr
		}
		providerIDs := make([]int64, 0)
		for rows.Next() {
			var providerID int64
			if scanErr := rows.Scan(&providerID); scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			providerIDs = append(providerIDs, providerID)
		}
		iterErr := rows.Err()
		closeErr := rows.Close()
		if iterErr != nil {
			return iterErr
		}
		if closeErr != nil {
			return closeErr
		}
		count = int64(len(providerIDs))
		if len(providerIDs) == 0 {
			return nil
		}
		return r.enqueue(txCtx, exec, ProviderBulkChanged, nil, nil, map[string]any{"provider_ids": providerIDs})
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// RevertProxyFallback restores proxy_id from a nonnull fallback origin, strips
// deprecated and proxy-scoped usage snapshots (Ollama Cloud and
// cn_usage_monitor_snapshot), increments version, and writes its outbox row in
// one transaction. No affected row returns ErrProviderNotInFallback.
func (r *ProviderStore) RevertProxyFallback(ctx context.Context, providerID int64) error {
	_, err := r.runStateUpdateWithOutbox(ctx, providerID, stateSyncNone, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		changed, execErr := execAffectsRow(txCtx, exec, `
			UPDATE providers
			SET proxy_id = proxy_fallback_origin_id,
				proxy_fallback_origin_id = NULL,
				extra = `+stripDeprecatedAndProxyScopedExtraKeysSQL("COALESCE(extra, '{}'::jsonb)")+`,
				version = version + 1,
				updated_at = NOW()
			WHERE id = $1
				AND proxy_fallback_origin_id IS NOT NULL
				AND deleted_at IS NULL
		`, providerID)
		if execErr != nil {
			return false, execErr
		}
		if !changed {
			return false, acctcore.ErrProviderNotInFallback
		}
		return true, nil
	})
	return err
}

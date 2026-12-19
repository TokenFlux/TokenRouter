package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// grok_credentials.go conditionally writes Grok credential failures, refreshed
// credentials, and temporary pauses.
// Grok credential failures and refresh results are conditional on the
// identity (and providers.version when captured on CredentialMutationSnapshot)
// that produced the request. Complete JSONB credentials protect refreshed
// tokens; refresh and request-containment paths also compare nullable proxy IDs.
//
// Each mutation runs through runStateUpdateWithOutbox so the conditional UPDATE
// (incrementing providers.version) and its deduplicated ProviderChanged outbox
// row commit atomically through ProviderEvents.Write (preserving dedup_key).
// Matched writes then synchronize the current snapshot with a short context
// detached from caller cancellation.

// SetGrokCredentialErrorIfMatch marks the matching active Grok OAuth identity
// as errored and disables scheduling. The row must still be schedulable,
// match the captured credentials/proxy (and version when positive), and stay
// outside pause, rate-limit, overload, and enabled-expiry exclusions.
func (r *ProviderStore) SetGrokCredentialErrorIfMatch(
	ctx context.Context,
	id int64,
	snapshot acctcore.CredentialMutationSnapshot,
	errorMsg string,
	proxyInvalidReason string,
) (bool, error) {
	where := `a.id = $3
		AND a.deleted_at IS NULL
		AND a.status = $4
		AND a.platform = $5
		AND a.type = $6
		AND a.schedulable IS TRUE
		AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())
		AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= NOW())
		AND (a.overload_until IS NULL OR a.overload_until <= NOW())
		AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > NOW())
		AND a.credentials = $7::jsonb
		AND a.proxy_id IS NOT DISTINCT FROM $8
		AND ($2 <> $9 OR (
			a.proxy_id IS NOT NULL AND NOT EXISTS (
				SELECT 1 FROM proxies p WHERE p.id = a.proxy_id AND p.deleted_at IS NULL
			)
		))`
	args := []any{
		acctcore.StatusError, errorMsg, id, acctcore.StatusActive,
		capability.PlatformGrok, capability.ProviderTypeOAuth,
		snapshot.CredentialsJSON, snapshot.ProxyID, proxyInvalidReason,
	}
	where, args = appendExpectedVersionClause(where, args, "a.version", snapshot.Version)
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET status = $1,
				error_message = $2,
				schedulable = FALSE,
				version = a.version + 1,
				updated_at = NOW()
			WHERE `+where, args...)
	})
}

// SetGrokOAuthErrorIfCredentialsUnchanged marks an active Grok OAuth row with
// a missing or BTRIM-empty refresh token as errored while credentials still
// match expectedCredentials.
func (r *ProviderStore) SetGrokOAuthErrorIfCredentialsUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	errorMsg string,
) (bool, error) {
	if r == nil || (r.client == nil && r.sql == nil) {
		return false, errors.New("provider repository SQL executor is not configured")
	}
	expectedJSON, err := json.Marshal(normalizeJSONMap(expectedCredentials))
	if err != nil {
		return false, err
	}
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET status = $1,
				error_message = $2,
				schedulable = FALSE,
				version = a.version + 1,
				updated_at = NOW()
			WHERE a.id = $3
				AND a.deleted_at IS NULL
				AND a.platform = $4
				AND a.type = $5
				AND a.status = $6
				AND a.credentials = $7::jsonb
				AND NULLIF(BTRIM(a.credentials->>'refresh_token'), '') IS NULL
		`, acctcore.StatusError, errorMsg, id, capability.PlatformGrok, capability.ProviderTypeOAuth, acctcore.StatusActive, string(expectedJSON))
	})
}

// UpdateGrokOAuthCredentialsIfUnchanged replaces a Grok OAuth credential
// object when complete expected credentials and nullable proxy ID still match.
func (r *ProviderStore) UpdateGrokOAuthCredentialsIfUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	credentials map[string]any,
) (bool, error) {
	if r == nil || (r.client == nil && r.sql == nil) {
		return false, errors.New("provider repository SQL executor is not configured")
	}
	expectedJSON, err := json.Marshal(normalizeJSONMap(expectedCredentials))
	if err != nil {
		return false, err
	}
	credentialsJSON, err := json.Marshal(normalizeJSONMap(credentials))
	if err != nil {
		return false, err
	}
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET credentials = $1::jsonb,
				version = a.version + 1,
				updated_at = NOW()
			WHERE a.id = $2
				AND a.deleted_at IS NULL
				AND a.platform = $3
				AND a.type = $4
				AND a.credentials = $5::jsonb
				AND a.proxy_id IS NOT DISTINCT FROM $6
		`, string(credentialsJSON), id, capability.PlatformGrok, capability.ProviderTypeOAuth, string(expectedJSON), expectedProxyID)
	})
}

// SetGrokOAuthRefreshErrorIfCredentialsUnchanged marks the active Grok OAuth
// identity observed by a failed background refresh as errored.
func (r *ProviderStore) SetGrokOAuthRefreshErrorIfCredentialsUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	errorMsg string,
) (bool, error) {
	if r == nil || (r.client == nil && r.sql == nil) {
		return false, errors.New("provider repository SQL executor is not configured")
	}
	expectedJSON, err := json.Marshal(normalizeJSONMap(expectedCredentials))
	if err != nil {
		return false, err
	}
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET status = $1,
				error_message = $2,
				schedulable = FALSE,
				version = a.version + 1,
				updated_at = NOW()
			WHERE a.id = $3
				AND a.deleted_at IS NULL
				AND a.platform = $4
				AND a.type = $5
				AND a.status = $6
				AND a.credentials = $7::jsonb
				AND a.proxy_id IS NOT DISTINCT FROM $8
		`, acctcore.StatusError, errorMsg, id, capability.PlatformGrok, capability.ProviderTypeOAuth, acctcore.StatusActive, string(expectedJSON), expectedProxyID)
	})
}

// SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged records a
// background-refresh pause while complete credentials, proxy ID, and active
// Grok OAuth status still match and no equal or later pause is stored.
func (r *ProviderStore) SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	until time.Time,
	reason string,
) (bool, error) {
	if r == nil || (r.client == nil && r.sql == nil) {
		return false, errors.New("provider repository SQL executor is not configured")
	}
	expectedJSON, err := json.Marshal(normalizeJSONMap(expectedCredentials))
	if err != nil {
		return false, err
	}
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET temp_unschedulable_until = $1,
				temp_unschedulable_reason = $2,
				version = a.version + 1,
				updated_at = NOW()
			WHERE a.id = $3
				AND a.deleted_at IS NULL
				AND a.platform = $4
				AND a.type = $5
				AND a.status = $6
				AND a.credentials = $7::jsonb
				AND a.proxy_id IS NOT DISTINCT FROM $8
				AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1)
		`, until, reason, id, capability.PlatformGrok, capability.ProviderTypeOAuth, acctcore.StatusActive, string(expectedJSON), expectedProxyID)
	})
}

// SetGrokCredentialTempUnschedulableIfMatch contains a request-time Grok
// credential failure while its identity (and version when positive) remains
// eligible.
func (r *ProviderStore) SetGrokCredentialTempUnschedulableIfMatch(
	ctx context.Context,
	id int64,
	snapshot acctcore.CredentialMutationSnapshot,
	until time.Time,
	reason string,
) (bool, error) {
	where := `a.id = $3
		AND a.deleted_at IS NULL
		AND a.status = $4
		AND a.platform = $5
		AND a.type = $6
		AND a.schedulable IS TRUE
		AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())
		AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= NOW())
		AND (a.overload_until IS NULL OR a.overload_until <= NOW())
		AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > NOW())
		AND a.credentials = $7::jsonb
		AND a.proxy_id IS NOT DISTINCT FROM $8`
	args := []any{
		until, reason, id, acctcore.StatusActive,
		capability.PlatformGrok, capability.ProviderTypeOAuth,
		snapshot.CredentialsJSON, snapshot.ProxyID,
	}
	where, args = appendExpectedVersionClause(where, args, "a.version", snapshot.Version)
	return r.runStateUpdateWithOutbox(ctx, id, stateSyncDetachedAfterCommit, func(txCtx context.Context, _ *dbent.Client, exec postgresinfra.Executor) (bool, error) {
		return execAffectsRow(txCtx, exec, `
			UPDATE providers AS a
			SET temp_unschedulable_until = CASE
					WHEN a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1 THEN $1
					ELSE a.temp_unschedulable_until
				END,
				temp_unschedulable_reason = $2,
				version = a.version + 1,
				updated_at = NOW()
			WHERE `+where, args...)
	})
}

package postgres

import (
	"context"
	"database/sql"
	"fmt"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
)

// provider_usage_store.go resets provider quota and rate-limit cooldown state
// alongside its transactional scheduler-change event and post-commit snapshot
// synchronization.
// When constructed with a *sql.DB, the quota reset and Changed outbox callback
// run inside a single transaction so a failed outbox enqueue rolls back the
// reset; Sync runs only after commit succeeds. When constructed with a *sql.Tx
// or *ent.Tx, both run inside the caller-owned transaction without beginning or
// committing a nested transaction.

// ProviderUsageOptions supplies optional transactional change publication and
// post-commit synchronization for provider usage resets.
type ProviderUsageOptions struct {
	// Changed enqueues a scheduler change event inside the same transaction as
	// the quota reset. Returning an error rolls back a store-owned transaction
	// and propagates the error to the caller without invoking Sync.
	Changed func(context.Context, postgresinfra.Executor, int64) error // optional transactional provider change event
	// Sync runs after the reset transaction succeeds (or after the caller-owned
	// transaction statements succeed when exec is a *sql.Tx or *ent.Tx).
	Sync func(context.Context, int64) // optional reset snapshot synchronization
}

// ProviderUsageStore applies provider usage reset statements atomically with
// their scheduler outbox event when supplied a *sql.DB, *sql.Tx, or *ent.Tx.
type ProviderUsageStore struct {
	exec    postgresinfra.Executor // bound provider usage executor
	options ProviderUsageOptions   // transactional and post-commit callbacks
}

// NewProviderUsageStore binds a caller-owned executor and optional
// transactional outbox and snapshot-sync callbacks.
func NewProviderUsageStore(exec postgresinfra.Executor, options ProviderUsageOptions) *ProviderUsageStore {
	return &ProviderUsageStore{exec: exec, options: options}
}

// ResetQuotaUsedAndClearRateLimitCooldown resets quota/rate-limit state and
// invokes Changed inside the same transaction before running optional Sync.
// Statement or Changed errors stop Sync and roll back a store-owned *sql.DB
// transaction.
func (s *ProviderUsageStore) ResetQuotaUsedAndClearRateLimitCooldown(ctx context.Context, id int64) error {
	switch exec := s.exec.(type) {
	case *sql.DB:
		tx, err := exec.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := s.resetInTx(ctx, tx, id); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	case *sql.Tx, *dbent.Tx:
		if err := s.resetInTx(ctx, exec, id); err != nil {
			return err
		}
	default:
		if s.options.Changed != nil {
			return fmt.Errorf("provider quota reset outbox requires *sql.DB, *sql.Tx, or *ent.Tx executor, got %T", s.exec)
		}
		if err := ProviderUsageInTx(s.exec).ResetAndClearRateLimitCooldown(ctx, id); err != nil {
			return err
		}
	}
	if s.options.Sync != nil {
		s.options.Sync(ctx, id)
	}
	return nil
}

func (s *ProviderUsageStore) resetInTx(ctx context.Context, exec postgresinfra.Executor, id int64) error {
	if err := ProviderUsageInTx(exec).ResetAndClearRateLimitCooldown(ctx, id); err != nil {
		return err
	}
	if s.options.Changed != nil {
		if err := s.options.Changed(ctx, exec, id); err != nil {
			return err
		}
	}
	return nil
}

package notification

import (
	"context"
	"log/slog"
	"time"
)

// delivery_cleanup.go purges expired notification_email_delivery:* tracking
// markers stored in the settings table in bounded batches. Each run deletes
// records older than the configured retention period until fewer than one full
// batch remains or the caller's context is cancelled, keeping table size
// bounded without holding long-lived delete locks.

const (
	// DefaultDeliveryRetention retains email delivery deduplication markers for 90 days.
	DefaultDeliveryRetention = 90 * 24 * time.Hour
	// DefaultDeliveryCleanupInterval runs one batched sweep per day.
	DefaultDeliveryCleanupInterval = 24 * time.Hour
	// DefaultDeliveryCleanupBatchSize caps the rows deleted per SQL statement.
	DefaultDeliveryCleanupBatchSize = 500

	defaultDeliveryCleanupPassTimeout = 30 * time.Second
)

// ExpiredSettingDeleter removes stale rows matching a key prefix in bounded batches.
type ExpiredSettingDeleter interface {
	// DeleteExpiredByPrefix deletes up to limit rows whose key starts with prefix
	// and whose updated_at timestamp is strictly before cutoff.
	DeleteExpiredByPrefix(ctx context.Context, prefix string, cutoff time.Time, limit int) (int64, error)
}

// CleanupExpiredDeliveries deletes expired notification_email_delivery:* rows
// in batches until a partial batch is observed, an error occurs, or ctx ends.
// Nonpositive retention or batchSize values use their package defaults, and a
// zero now defaults to time.Now().
func CleanupExpiredDeliveries(ctx context.Context, store ExpiredSettingDeleter, now time.Time, retention time.Duration, batchSize int) (int64, error) {
	if store == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	if retention <= 0 {
		retention = DefaultDeliveryRetention
	}
	if batchSize <= 0 {
		batchSize = DefaultDeliveryCleanupBatchSize
	}
	cutoff := now.Add(-retention)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		deleted, err := store.DeleteExpiredByPrefix(ctx, notificationEmailDeliveryKeyPrefix, cutoff, batchSize)
		total += deleted
		if err != nil {
			return total, err
		}
		if deleted < int64(batchSize) {
			return total, nil
		}
	}
}

// RunDeliveryCleanupLoop executes CleanupExpiredDeliveries immediately and then
// on every interval tick until ctx is cancelled. Each pass uses a bounded
// thirty-second timeout; errors are logged and retried on the next tick.
func RunDeliveryCleanupLoop(ctx context.Context, store ExpiredSettingDeleter, interval, retention time.Duration, batchSize int) {
	if store == nil {
		return
	}
	if interval <= 0 {
		interval = DefaultDeliveryCleanupInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		passCtx, cancel := context.WithTimeout(ctx, defaultDeliveryCleanupPassTimeout)
		deleted, err := CleanupExpiredDeliveries(passCtx, store, time.Now(), retention, batchSize)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("notification delivery cleanup failed", "deleted", deleted, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

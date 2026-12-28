package postgres

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/plugin"
)

// kv_maintenance.go manages durable per-plugin quotas and expired row cleanup.
// Migration 362 maintains the counters on the actual mutation path so reading
// one plugin's usage never scans the keyspace or serializes stored JSON.

// KVStorage reads limits and charges from one row. A plugin without keys
// or an explicit policy starts with the migration's default ceilings.
func (s *Store) KVStorage(ctx context.Context, id string) (plugin.KVStorage, error) {
	rows, err := s.selectedClient(ctx).QueryContext(ctx, `SELECT max_keys,max_bytes,used_keys,used_bytes
FROM plugin_kv_storage WHERE plugin_id=$1`, id)
	if err != nil {
		return plugin.KVStorage{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return plugin.KVStorage{KVQuota: plugin.KVQuota{MaxKeys: plugin.KVDefaultKeys, MaxBytes: plugin.KVDefaultBytes}}, rows.Err()
	}
	return scanKVStorage(rows)
}

// SetKVQuota atomically updates only the two ceilings and their audit fields.
// Concurrent first writes may create the row without replacing a saved policy.
// Lowering either limit never removes data or prevents updating a live key.
func (s *Store) SetKVQuota(ctx context.Context, id string, q plugin.KVQuota, actor int64) (plugin.KVStorage, error) {
	rows, err := s.selectedClient(ctx).QueryContext(ctx, `INSERT INTO plugin_kv_storage(plugin_id,max_keys,max_bytes,updated_by)
VALUES($1,$2,$3,$4)
ON CONFLICT(plugin_id) DO UPDATE SET max_keys=EXCLUDED.max_keys,max_bytes=EXCLUDED.max_bytes,
updated_by=EXCLUDED.updated_by,updated_at=statement_timestamp()
RETURNING max_keys,max_bytes,used_keys,used_bytes`, id, q.MaxKeys, q.MaxBytes, actor)
	if err != nil {
		return plugin.KVStorage{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return plugin.KVStorage{}, err
		}
		return plugin.KVStorage{}, plugin.ErrPluginNotFound
	}
	value, err := scanKVStorage(rows)
	if err != nil {
		return plugin.KVStorage{}, err
	}
	return value, rows.Close()
}

// scanKVStorage decodes the projection shared by reads and policy changes.
func scanKVStorage(row rowScanner) (plugin.KVStorage, error) {
	var value plugin.KVStorage
	err := row.Scan(&value.MaxKeys, &value.MaxBytes, &value.Keys, &value.Bytes)
	return value, err
}

// KVExpire commits one bounded batch while skipping rows owned by active writes.
// The caller schedules subsequent batches and supplies the run budget. Locked
// expired rows remain for a later run, so cleanup never waits behind plugin work.
func (s *Store) KVExpire(ctx context.Context, limit int) (int64, error) {
	result, err := s.selectedClient(ctx).ExecContext(ctx, `WITH expired AS (
SELECT ctid FROM plugin_kv WHERE expires_at<=statement_timestamp() LIMIT $1 FOR UPDATE SKIP LOCKED
) DELETE FROM plugin_kv AS records USING expired WHERE records.ctid=expired.ctid`, limit)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

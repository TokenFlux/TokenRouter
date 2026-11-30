-- Drop verified unused indexes concurrently without blocking live reads or writes.
DROP INDEX CONCURRENTLY IF EXISTS idx_ops_system_logs_message_search;
DROP INDEX CONCURRENTLY IF EXISTS idx_usage_user_activity_last_used;
DROP INDEX CONCURRENTLY IF EXISTS idx_api_keys_last_used_at;

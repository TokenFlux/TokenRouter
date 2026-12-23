CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_terminal_event
    ON ops_error_logs (upstream_event_status_code, created_at, id)
    WHERE upstream_event_status_code IS NOT NULL;

-- Stop the previous server before upgrading. Global counters now use the
-- multidimensional rollups and retained logs. Older global-only totals
-- cannot be attributed to users or models. Preserve all analytics progress.
DROP TABLE IF EXISTS
    usage_dashboard_hourly_users,
    usage_dashboard_daily_users,
    usage_dashboard_hourly,
    usage_dashboard_daily,
    usage_dashboard_aggregation_watermark;

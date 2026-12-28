-- Retained KV outlives installation snapshots, including development sources.
-- The upgrade transaction serializes this one-time backfill with every writer.
LOCK TABLE plugin_kv IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS plugin_kv_storage (
    plugin_id VARCHAR(80) PRIMARY KEY,
    used_keys BIGINT NOT NULL DEFAULT 0 CHECK (used_keys >= 0),
    used_bytes BIGINT NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
    max_keys BIGINT NOT NULL DEFAULT 500000 CHECK (max_keys BETWEEN 0 AND 2147483647),
    max_bytes BIGINT NOT NULL DEFAULT 1073741824 CHECK (max_bytes BETWEEN 0 AND 9007199254740991),
    updated_by BIGINT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Use exactly the historical JSONB text + UTF-8 key accounting unit.
-- Reapplying the DDL must not replace an operator's explicit ceilings.
UPDATE plugin_kv_storage SET used_keys=0, used_bytes=0;
INSERT INTO plugin_kv_storage(plugin_id, used_keys, used_bytes)
SELECT plugin_id, count(*), sum(octet_length(key) + octet_length(value::text))
FROM plugin_kv GROUP BY plugin_id
ON CONFLICT (plugin_id) DO UPDATE
SET used_keys=EXCLUDED.used_keys, used_bytes=EXCLUDED.used_bytes;

-- Only the actual outcome of an UPSERT fires this row trigger. The storage
-- row serializes concurrent admissions for different keys of one namespace.
-- Raising here rolls back both the record and its delta, including on retry.
CREATE OR REPLACE FUNCTION plugin_kv_account_write() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    usage plugin_kv_storage%ROWTYPE;
    growth boolean;
    bytes_delta bigint;
BEGIN
    bytes_delta := octet_length(NEW.key) + octet_length(NEW.value::text);
    IF TG_OP = 'INSERT' THEN
        growth := true;
        INSERT INTO plugin_kv_storage AS current_usage(plugin_id, used_keys, used_bytes)
        VALUES (NEW.plugin_id, 1, bytes_delta)
        ON CONFLICT (plugin_id) DO UPDATE
        SET used_keys=current_usage.used_keys + 1, used_bytes=current_usage.used_bytes + EXCLUDED.used_bytes
        RETURNING * INTO usage;
    ELSE
        IF OLD.plugin_id <> NEW.plugin_id THEN
            RAISE EXCEPTION 'Cannot move a KV record between plugins';
        END IF;
        growth := OLD.expires_at IS NOT NULL AND OLD.expires_at <= statement_timestamp()
                  AND (NEW.expires_at IS NULL OR NEW.expires_at > statement_timestamp());
        bytes_delta := bytes_delta - octet_length(OLD.key) - octet_length(OLD.value::text);
        IF bytes_delta = 0 AND NOT growth THEN
            RETURN NULL;
        END IF;
        UPDATE plugin_kv_storage SET used_bytes=used_bytes + bytes_delta
        WHERE plugin_id=NEW.plugin_id RETURNING * INTO STRICT usage;
    END IF;

    -- Live records can still be edited after a quota reduction. Reusing an
    -- expired key is logical growth even though it reuses the physical row.
    IF growth AND (usage.used_keys > usage.max_keys OR usage.used_bytes > usage.max_bytes
        OR (TG_OP = 'UPDATE' AND (usage.used_keys >= usage.max_keys
            OR usage.used_bytes - bytes_delta >= usage.max_bytes))) THEN
        RAISE EXCEPTION 'Plugin KV quota exceeded' USING ERRCODE = 'PZ001';
    END IF;
    RETURN NULL;
END
$$;

-- Reclaim one aggregate delta per affected namespace on cleanup and purge.
CREATE OR REPLACE FUNCTION plugin_kv_account_removal() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'TRUNCATE' THEN
        UPDATE plugin_kv_storage SET used_keys=0, used_bytes=0;
    ELSE
        UPDATE plugin_kv_storage AS s
        SET used_keys=s.used_keys-d.keys_removed, used_bytes=s.used_bytes-d.bytes_removed
        FROM (SELECT plugin_id, count(*) AS keys_removed,
                     sum(octet_length(key) + octet_length(value::text)) AS bytes_removed
              FROM removed GROUP BY plugin_id) AS d
        WHERE s.plugin_id=d.plugin_id;
    END IF;
    RETURN NULL;
END
$$;

CREATE OR REPLACE TRIGGER plugin_kv_account_write
AFTER INSERT OR UPDATE ON plugin_kv FOR EACH ROW EXECUTE FUNCTION plugin_kv_account_write();
CREATE OR REPLACE TRIGGER plugin_kv_account_delete
AFTER DELETE ON plugin_kv REFERENCING OLD TABLE AS removed
FOR EACH STATEMENT EXECUTE FUNCTION plugin_kv_account_removal();
CREATE OR REPLACE TRIGGER plugin_kv_account_truncate
AFTER TRUNCATE ON plugin_kv FOR EACH STATEMENT EXECUTE FUNCTION plugin_kv_account_removal();

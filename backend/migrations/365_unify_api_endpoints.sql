-- The old standalone address and named list become one ordered setting.
-- Run with the old server stopped. Only the new setting is read after upgrade.
DO $$
DECLARE
    legacy text;
    original text;
    items jsonb := '[]';
    result jsonb := '[]';
    warnings jsonb := '[]';
    entry jsonb;
    pos integer;
    addr text;
    authority text;
    address_port text;
    identifier text;
    bad boolean;
    trim_chars CONSTANT text := E' \t\r\n\f\013';
BEGIN
    IF EXISTS (SELECT FROM settings WHERE key = 'api_endpoints') THEN
        -- Preserve an explicitly saved (including empty) replacement on replay.
        DELETE FROM settings WHERE key IN ('custom_endpoints', 'api_base_url');
        RETURN;
    END IF;

    SELECT value INTO original FROM settings WHERE key = 'custom_endpoints';
    SELECT btrim(value, trim_chars) INTO legacy FROM settings WHERE key = 'api_base_url';
    IF coalesce(btrim(original, trim_chars), '') <> '' THEN
        BEGIN
            items := original::jsonb;
        EXCEPTION WHEN data_exception THEN
            -- Never include the failed JSON, parser detail or credentials in logs.
            items := NULL;
        END;
        IF jsonb_typeof(items) IS DISTINCT FROM 'array' THEN
            warnings := warnings || jsonb_build_object('field', 'custom_endpoints', 'reason', 'invalid_list');
            items := '[]';
        END IF;
    END IF;

    -- Visit the standalone URL last so it can reuse any matching named record.
    -- Positions of old rows are captured before trimming or skipping any entry.
    FOR entry, pos IN
        SELECT value, idx FROM (
            SELECT value, ordinality::integer AS idx FROM jsonb_array_elements(items) WITH ORDINALITY
            UNION ALL
            SELECT jsonb_build_object('name', 'API Endpoint', 'endpoint', legacy, 'description', '',
                'localization', jsonb_build_object(
                    'source_locale', 'en', 'revision', 1, 'source_revision', 1,
                    'source', jsonb_build_object('name', 'API Endpoint', 'description', ''),
                    'translations', jsonb_build_object('zh-Hans', jsonb_build_object(
                        'source_revision', 1, 'value', jsonb_build_object('name', 'API 端点', 'description', ''))))), 0
            WHERE coalesce(legacy, '') <> ''
        ) AS candidates ORDER BY idx = 0, idx
    LOOP
        addr := btrim(entry->>'endpoint', trim_chars);
        bad := jsonb_typeof(entry->'endpoint') IS DISTINCT FROM 'string'
            OR coalesce(addr, '') = '' OR octet_length(addr) > 2048
            OR addr ~ '[[:space:][:cntrl:]?#]' OR strpos(addr, chr(92)) > 0
            OR strpos(regexp_replace(addr, '%[0-9a-fA-F]{2}', '', 'g'), '%') > 0
            OR addr ~* '%(0[0-9a-f]|1[0-9a-f]|7f)';
        IF NOT bad AND left(addr, 1) = '/' THEN
            bad := left(addr, 2) = '//';
        ELSIF NOT bad THEN
            authority := substring(addr FROM '(?i)^https?://([^/]+)');
            bad := authority IS NULL OR authority !~ '^(\[[0-9a-fA-F:.]+\]|[[:alnum:]_.-]+)(:[0-9]+)?$';
            address_port := substring(authority FROM ':([0-9]+)$');
            IF NOT bad AND address_port IS NOT NULL THEN
                bad := address_port::numeric > 65535;
            END IF;
            IF NOT bad AND left(authority, 1) = '[' THEN
                BEGIN
                    bad := family(substring(authority FROM '^\[([^]]+)\]')::inet) <> 6;
                EXCEPTION WHEN invalid_text_representation THEN
                    bad := true;
                END;
            END IF;
        END IF;
        IF bad OR coalesce(btrim(entry->>'name', trim_chars), '') = '' THEN
            warnings := warnings || jsonb_strip_nulls(jsonb_build_object(
                'field', CASE WHEN pos = 0 THEN 'api_base_url' ELSE 'custom_endpoints' END,
                'index', nullif(pos, 0), 'reason', CASE WHEN bad THEN 'invalid_address' ELSE 'missing_name' END));
            CONTINUE;
        END IF;
        IF pos = 0 AND EXISTS (SELECT FROM jsonb_array_elements(result) e WHERE e->>'endpoint' = addr) THEN
            CONTINUE;
        END IF;

        -- Match the historical identifier derived by site/content. Existing
        -- localized records keep their ID and the entire localization object.
        identifier := entry->>'id';
        IF coalesce(identifier, '') !~ '^[a-zA-Z0-9_-]{1,32}$' THEN
            identifier := left(encode(sha256(convert_to('endpoint:' || (pos-1)::text || ':' || (entry->>'endpoint'), 'UTF8')), 'hex'), 16);
        END IF;
        WHILE EXISTS (SELECT FROM jsonb_array_elements(result) e WHERE e->>'id' = identifier) LOOP
            identifier := replace(gen_random_uuid()::text, '-', '');
        END LOOP;
        entry := (entry - 'localization_resolution') || jsonb_build_object(
            'id', identifier, 'endpoint', addr, 'name', entry->>'name',
            'description', coalesce(entry->>'description', ''));
        IF pos = 0 THEN
            result := jsonb_build_array(entry) || result;
        ELSE
            result := result || entry;
        END IF;
    END LOOP;

    INSERT INTO settings (key, value) VALUES ('api_endpoints', result::text);
    IF jsonb_array_length(warnings) > 0 THEN
        INSERT INTO ops_system_logs (level, component, message, extra)
        VALUES ('warn', 'migration.api_endpoints', 'Skipped invalid API endpoint configuration',
                jsonb_build_object('issues', warnings, 'retained', jsonb_array_length(result)));
    END IF;
    DELETE FROM settings WHERE key IN ('custom_endpoints', 'api_base_url');
END $$;

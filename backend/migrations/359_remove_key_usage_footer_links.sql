-- Remove local links to the retired public page once, preserving the order,
-- IDs and localized content of unrelated footer entries.
DO $$
DECLARE
    retired CONSTANT text := '^/key-usage/?([?#]|$)';
    original jsonb;
    cleaned jsonb := '[]';
    column_item jsonb;
    links jsonb;
    link jsonb;
    translations jsonb;
    lang text;
BEGIN
    BEGIN
        SELECT value::jsonb INTO original FROM settings WHERE key = 'footer_links' FOR UPDATE;
    EXCEPTION WHEN invalid_text_representation THEN
        -- Older installations can store an empty string for an unset footer.
        RETURN;
    END;
    IF jsonb_typeof(original) IS DISTINCT FROM 'array' THEN
        RETURN;
    END IF;

    FOR column_item IN SELECT jsonb_array_elements(original) LOOP
        IF jsonb_typeof(column_item->'links') IS DISTINCT FROM 'array' OR column_item->'links' = '[]'::jsonb THEN
            cleaned := cleaned || jsonb_build_array(column_item);
            CONTINUE;
        END IF;
        links := '[]';
        FOR link IN SELECT jsonb_array_elements(column_item->'links') LOOP
            IF btrim(link->>'url') ~* retired THEN
                CONTINUE;
            END IF;

            -- A translation can override a valid source destination. Drop only
            -- that translation so the locale falls back to the source link.
            translations := link #> '{localization,translations}';
            IF jsonb_typeof(translations) = 'object' THEN
                FOR lang IN SELECT key FROM jsonb_each(translations) WHERE btrim(value #>> '{value,url}') ~* retired LOOP
                    link := link #- ARRAY['localization', 'translations', lang];
                END LOOP;
            END IF;
            links := links || jsonb_build_array(link);
        END LOOP;
        IF links <> '[]'::jsonb THEN
            cleaned := cleaned || jsonb_set(column_item, '{links}', links);
        END IF;
    END LOOP;

    IF cleaned <> original THEN
        UPDATE settings SET value = cleaned::text, updated_at = now() WHERE key = 'footer_links';
    END IF;
END $$;

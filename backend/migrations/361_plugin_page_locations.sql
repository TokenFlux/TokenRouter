ALTER TABLE plugin_installations
    ADD COLUMN IF NOT EXISTS page_locations jsonb NOT NULL DEFAULT '{}'::jsonb;

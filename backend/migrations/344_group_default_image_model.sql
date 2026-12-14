-- Empty strings inherit the runtime default, including on existing groups.
ALTER TABLE groups ADD COLUMN IF NOT EXISTS default_image_model TEXT NOT NULL DEFAULT '';

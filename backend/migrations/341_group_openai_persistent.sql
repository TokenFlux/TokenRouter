-- Existing groups retain access until an administrator explicitly disables
-- persistent reasoning. Older binaries can continue to omit this column.
ALTER TABLE groups ADD COLUMN IF NOT EXISTS openai_persistent_enabled BOOLEAN NOT NULL DEFAULT TRUE;

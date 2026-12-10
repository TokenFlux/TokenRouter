-- Add claude_code_allowed_clients to groups so claude_code_only restrictions can select individual official Claude Code client surfaces while keeping existing restricted groups compatible with all five surfaces.
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS claude_code_allowed_clients JSONB NOT NULL DEFAULT '["cli","desktop","vscode","sdk","other"]'::jsonb;

COMMENT ON COLUMN groups.claude_code_allowed_clients IS
    'Allowed official Claude Code client surfaces when claude_code_only is enabled: cli, desktop, vscode, sdk, other';

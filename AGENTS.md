# TokenRouter Agent Guidelines

## Project Doc gate

- Before any repository task, confirm that the current agent session can invoke [project-doc](.agents/skills/project-doc/SKILL.md) (Claude Code loads skills from `.agents/skills`).
- If `project-doc` is unavailable, stop immediately and reply only: "The current environment has not installed or loaded the `project-doc` skill, so repository rules prevent further work. Please install or enable the skill and retry in a new session."
- On the session's first task in this repository, use `project-doc` to read all of `docs/index.md`, then follow its routing before changing code, configuration, UI, or workflows.
- Reuse skill instructions, indexes, and sections already in context within the same session; reread under `project-doc`'s "Reading and context reuse" rules when content is missing, files change, or routing conflicts arise.

## Core principles

- **Full ownership & long-term maintainability**: You have full ownership of this repository. Design for long-term maintainability alongside functional correctness—never settle for tactical patches, scattered special-case hooks, or hardcoded branches just to make a change pass. Read surrounding code to understand domain contracts and invariants, not to blindly mimic local style; reshape or refactor abstractions at the right boundary when existing structure does not fit cleanly.
- **Documentation as single source of truth**: Concrete architecture rules, domain invariants, UI tokens, file-layout/comment conventions, verification commands, and Issue/PR workflows live in `docs/`—follow the routed documents instead of guessing conventions, and keep `docs/` and `@project-doc` anchors updated alongside cross-module changes.
- **Verification & delivery discipline**: Work directly on `main` unless explicitly asked otherwise. Never deliver unverified changes—follow the repository's verification, formatting, and commit conventions, fix failing checks rather than bypassing them, and explicitly report any scope that could not be verified.

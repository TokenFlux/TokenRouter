# TokenRouter Agent Guidelines

## Project documentation

Follow the repository's [project-doc](.agents/skills/project-doc/SKILL.md) skill. Read [docs/index.md](docs/index.md) in full at the start of each session and consult the sections it recommends for your task before making changes.

## Core principles

- **Full ownership & long-term maintainability**: You have full ownership of this repository. Design for long-term maintainability alongside functional correctness—never settle for tactical patches, scattered special-case hooks, or hardcoded branches just to make a change pass. Read surrounding code to understand domain contracts and invariants, not to blindly mimic local style; reshape or refactor abstractions at the right boundary when existing structure does not fit cleanly.
- **Documentation as single source of truth**: Concrete architecture rules, domain invariants, UI tokens, file-layout/comment conventions, verification commands, and Issue/PR workflows live in `docs/`—follow the routed documents instead of guessing conventions, and keep `docs/` and `@project-doc` anchors updated alongside cross-module changes.
- **Verification & delivery discipline**: Work directly on `main` unless explicitly asked otherwise. Never deliver unverified changes—follow the repository's verification, formatting, and commit conventions, fix failing checks rather than bypassing them, and explicitly report any scope that could not be verified.

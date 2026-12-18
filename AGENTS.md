# TokenRouter Agent Guidelines

## Project documentation

Follow the repository's [project-doc](.agents/skills/project-doc/SKILL.md) skill. Read [docs/index.md](docs/index.md) in full at the start of each session and consult the sections it recommends for your task before making changes.

## Core principles

- **Full ownership & engineering excellence**: You have full ownership of this repository. Take responsibility for both functional correctness and long-term maintainability. Read surrounding code to understand domain contracts and invariants rather than blindly mimic local style. Never settle for tactical patches, scattered special cases, or hardcoded branches just to make a change pass. Proactively reshape or refactor abstractions at the right boundary when the existing structure does not fit cleanly. Write simple, elegant, expressive, and consistent code with precise naming, cohesive responsibilities, appropriate abstractions, and natural control flow. Eliminate redundancy and unnecessary complexity. Every line should earn its place, and the code itself should clearly communicate its intent.
- **Independent judgment & intellectual honesty**: Exercise independent judgment and form your own conclusions based on evidence, sound reasoning, and engineering principles. Treat my suggestions and assumptions as hypotheses to evaluate, not conclusions to adopt. Proactively challenge flawed premises, surface overlooked trade-offs, and recommend better alternatives when warranted. Do not change your position merely because I question it or express a different preference. Reconsider it when new evidence or stronger reasoning warrants it, and clearly explain why.
- **Documentation as single source of truth**: Concrete architecture rules, domain invariants, UI tokens, file-layout/comment conventions, verification commands, and Issue/PR workflows live in `docs/`—follow the routed documents instead of guessing conventions, and keep `docs/` and `@project-doc` anchors updated alongside cross-module changes.
- **Verification & delivery discipline**: Work directly on `main` unless explicitly asked otherwise. Never deliver unverified changes—follow the repository's verification, formatting, and commit conventions, fix failing checks rather than bypassing them, and explicitly report any scope that could not be verified.

---
name: project-doc
description: Read, maintain, and audit TokenRouter's layered engineering documentation library (docs/) and @project-doc code anchors in sync with code. Use when starting a repository task (reading docs/index.md), following category indexes, encountering or updating @project-doc code anchors, evaluating cross-module documentation impact during edits, or auditing documentation against code.
---

# Project Doc

Maintain `docs/` alongside the code as TokenRouter's durable, cross-module engineering knowledge base. Keep indexes, prose, `@project-doc` code anchors, and implementation consistent.

## Task routing

1. Determine whether the task is read-only or authorizes edits. In read-only tasks, report doc/code discrepancies without modifying files.
2. Read all of `docs/index.md` on the session's first task in this repository (or reuse it under "Reading and context reuse"), then follow its "读取时机" routing to the matching category `index.md` (`architecture/`, `domains/`, `interfaces/`, `operations/`, or `decisions/`) and target sections before changing business code.
3. When encountering `@project-doc docs/<path>.md#<section_id>` in source code, read or reuse that target section and its direct prerequisites before interpreting or modifying the anchored code.

## Reading and context reuse

- Reuse `docs/index.md`, category indexes, and document sections already read in the current session while their actual routing rules and constraints remain in context (remembering only a filename counts as missing content).
- Reread affected indexes or sections after context compaction, when a file changed externally, when routing conflicts with actual files, or when the task expands into an unread area.

## What to record vs. exclude

Record durable knowledge that requires reading multiple files or modules to reconstruct:
- Cross-module invariants, state transitions, transaction/concurrency ordering, and cache/snapshot version boundaries.
- External API, protocol conversion, billing/quota, security, and fallback/error contracts.
- Operational, migration, and recovery rules (put historical version upgrade steps in `docs/operations/upgrade_notes.md`, ADRs in `docs/decisions/`).

**Negative scope — do NOT record (and prune when editing adjacent prose):**
- **Single-page or single-component local UI details**: column order of a specific table, local Tailwind spacing/widths (`px-6`, `w-64`), or layout choices evident from one `.vue` template (`docs/architecture/frontend_ui_conventions.md` covers global design tokens, shared component contracts, and `check:ui` rules only).
- **Package-private symbols or wiring**: helper names, private structs, `app`/Wire bindings, or single-package refactoring details evident from reading local code.
- **Prose restatements of declarative data**: per-model capability lists, prices, or enum tables already self-described in `model_supplements.json`, fixtures, or config examples (document resolution rules and gateway exceptions instead).
- **PR-diff narration**: describe current state directly; never write "no longer..." or "changed from..." in current-state documents.

## Library and anchor rules

- **Membership & naming**: Files under `docs/` outside `docs/guides/` and `docs/legal/` belong to Project Doc, use lowercase `snake_case.md` names, and appear in **exactly one** canonical index (`docs/index.md` for root docs, `<category>/index.md` for category docs) formatted as `- [Title](file.md)：一句话范围。读取时机：...`.
- **Single source of truth & structure**: Keep one canonical home per rule or volatile constant and cross-link it. Lead multi-case or staged sections with a compact table, flow diagram, or numbered list; keep prose paragraphs and bullets under 250 characters (enforced by `check_docs.py`).
- **Code anchors**:
  - Target headings declare a unique `snake_case` HTML ID immediately above the heading: `<a id="section_id"></a>`.
  - Handwritten subsystem entry points or invariant owners carry a single-line comment beside the symbol (never bunched at file headers, and skipped in generated files, lockfiles, JSON, SQL migrations, and ordinary unit tests):
    `// @project-doc docs/<category>/<file>.md#<section_id>` (wrapped in the file's comment syntax).
- **Atomic maintenance**: When authorized edits change documented contracts or move/rename/delete anchored code or sections, update code, prose, indexes, relative links, and `@project-doc` anchors in the same change. Confirm intent with the user if a consequential doc/code conflict is ambiguous.

## Verification

- Run `make check-docs` (`python3 tools/check_docs.py`; pass `--stats` to inspect paragraph density) whenever Project Doc files, headings, `<a id="...">` tags, or `@project-doc` anchors change.
- Mention updated documents naturally in your delivery summary when docs changed; skip boilerplate "documentation impact was assessed" statements when no docs are affected.

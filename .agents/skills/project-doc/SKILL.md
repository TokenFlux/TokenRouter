---
name: project-doc
description: Find, audit, and maintain engineering documentation and @project-doc code anchors when working in TokenRouter.
---

# Project Doc

## Reading

Use `读取时机` in [docs/index.md](../../../docs/index.md) and the category indexes to select relevant sections. Reuse them unless context is missing, files have changed, or the index conflicts with the repository.

Before interpreting or changing code marked with `@project-doc`, read the linked section and its direct prerequisites.

When docs and code disagree, check [事实来源](../../../docs/project_overview.md#事实来源). Report discrepancies in read-only tasks or fix them within the scope of an edit. Ask only if the evidence leaves a consequential decision unresolved.

## What belongs in Project Doc

Record durable knowledge that spans modules, such as transaction ordering, cache consistency, API contracts, billing rules, security boundaries, and recovery procedures.

Omit local UI details, private helpers, wiring, and copies of declarative data. For example, document how pricing resolves across sources and leave individual prices in the catalog.

Describe current behavior directly. Put historical upgrade steps in `docs/operations/upgrade_notes.md` and architectural decisions in `docs/decisions/`.

## Writing and maintenance

- Project Doc covers Markdown under `docs/` except `guides/` and `legal/`. Use lowercase `snake_case.md` filenames.
- List each article once in its directory's `index.md` and link category indexes from `docs/index.md`. Use `- [Title](file.md)：一句话范围。读取时机：...`.
- Give each rule or volatile value one canonical home and link to it elsewhere. Keep paragraphs and bullets under 250 characters. Introduce multiple cases or stages with a compact table, diagram, or numbered list.
- Update affected docs, indexes, links, and anchors as part of any contract change, move, rename, or deletion.

## Code anchors

Place `<a id="section_id"></a>` immediately above the target heading in an indexed article. Use a stable `snake_case` ID unique within that file.

Place a single-line comment beside the handwritten entry point or symbol that owns the invariant, using the file's comment syntax. Avoid grouping anchors at file headers. Skip generated files, lockfiles, JSON, SQL migrations, and ordinary unit tests.

```go
// @project-doc docs/<path>.md#<section_id>
```

## Verification

Run `make check-docs` after changing Project Doc files or code anchors. The checker scans tracked source files, so verify anchors in untracked files separately. Use `python3 tools/check_docs.py --stats` to inspect paragraph lengths.

---
name: verify-project-context
description: Verify Ampule's maintained agent-readable product, architecture, status, roadmap, contribution, and CLAUDE context.
---

# Verify project context

Use this skill for changes to `CLAUDE.md`, top-level project context, ADR
indexes, roadmap status, or contribution ownership.

## Read

Read `docs/README.md` first. Confirm that each document contains only the kind
of truth assigned to it.

## Verify

Run:

```sh
make context-check
git diff --check
```

For a landed milestone, compare `docs/current-state.md` with the implementation,
Git history, and the named verification output. A roadmap line is not evidence.

Check these rules manually:

- `current-state.md` separates verified, implemented, in-progress, and planned
  work.
- Every `VERIFIED` claim names a command or concrete acceptance result.
- Production blockers are explicit.
- Every claimable work item has a dependency, owned area, acceptance criteria,
  and verification route.
- Architectural invariants link to an ADR when one exists.
- `CLAUDE.md` stays short and gives an unambiguous read order.
- A milestone change updates current state, roadmap, contribution map, and its
  ADR in the same change.

Do not copy conversation history into the repository.


# Ampule agent guide

Read these files in order before you change code:

1. [Product](docs/product.md)
2. [Architecture](docs/architecture.md)
3. [Current state](docs/current-state.md)
4. [Roadmap](docs/roadmap.md)
5. [Contribution map](docs/contribution-map.md)
6. The ADRs and verification skills for your work area

Use `docs/current-state.md` as the status source of truth. Do not infer that
roadmap work exists. Do not mark work verified without naming the command and
evidence.

Preserve the invariants in `docs/architecture.md`. Add or update an ADR when a
change alters one. Claim a work item in `docs/contribution-map.md` before broad
edits. Run the listed verification skill before handoff.

When a milestone lands, update current state, roadmap, contribution map, and
the relevant ADR in the same change. Run `make context-check` and `make check`.


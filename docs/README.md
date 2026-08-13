# Project context

These documents are Ampule's maintained project memory. They do not contain a
chat transcript.

| File | Owns | Update when |
| --- | --- | --- |
| [product.md](product.md) | Mission, users, product contract, and non-goals | The product boundary changes |
| [architecture.md](architecture.md) | Implemented system shape and invariants | A component, trust boundary, or lifecycle changes |
| [current-state.md](current-state.md) | Implemented, verified, in-progress, and blocked status | Any milestone or verification result changes |
| [roadmap.md](roadmap.md) | Ordered future milestones and dependencies | Priority or dependency changes |
| [contribution-map.md](contribution-map.md) | Claimable work, ownership, acceptance, and verification | Work starts, lands, or changes owner |
| [adr/](adr/) | Durable design decisions and their reasons | An invariant is introduced or replaced |

Status words have fixed meanings:

- `VERIFIED`: the implementation exists and the named acceptance proof passed.
- `IMPLEMENTED`: the implementation exists, but its full acceptance proof has not passed.
- `IN PROGRESS`: one owner is actively changing the listed area.
- `PLANNED`: no implementation claim is made.
- `BLOCKED`: work cannot proceed until the listed dependency is complete.

Do not copy implementation or verification status into other documents. Link
to `current-state.md` instead. The status column in `contribution-map.md`
records claim ownership only; it does not describe product maturity.
Run `make context-check` after every context update.

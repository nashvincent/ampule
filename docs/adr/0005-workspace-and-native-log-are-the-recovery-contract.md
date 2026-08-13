# ADR 0005: Workspace and native log are the recovery contract

- Status: Accepted
- Date: 2026-08-11

## Decision

Cold resume does not preserve guest CPU or memory state. Ampule restores a durable `/workspace` disk into a new microVM and starts the selected harness through its adapter. An adapter that needs native session files must keep them in a reserved directory within that workspace. Harness-native JSON is retained separately for replay and for supplying a native resume identifier when required.

The guest must flush the workspace before emitting its terminal request event. The local MVP persists the ext4 disk on one node. A later checkpoint implementation will seal immutable changed-block layers, upload them asynchronously, and atomically commit a manifest before another node may restore them.

## Consequences

- A request-boundary resume is simple and does not depend on VMM memory snapshots.
- There is no workspace scan or changed-file API in the platform contract.
- Node-local persistence is not sufficient for node-loss recovery; remote manifest commitment is the next durability milestone.
- Exact continuation in the middle of a process remains outside the initial product promise.

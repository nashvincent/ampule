# ADR 0003: Cold resume begins with durable disks

- Status: Superseded by ADR 0005
- Date: 2026-08-10

## Decision

The first resume mechanism persists two separate guest disks:

- `/workspace` contains customer files.
- `/session` contains harness-native state and native JSONL.

An execution node periodically seals changed disk layers, uploads immutable objects, and commits a manifest only after every referenced object is durable. Resume creates a new `ExecutionAttempt`, restores the latest committed manifests, assigns fresh attempt identity and credentials, boots a new microVM, and invokes the harness's native resume behavior.

CPU and memory snapshots are not required for the first correct resume implementation.

## Consequences

- A crash may roll back to the most recent committed disk checkpoint.
- Pause normally waits for a safe request boundary in the MVP.
- Memory snapshotting, lazy page loading, and mid-instruction continuation remain later optimizations.

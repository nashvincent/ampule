# Ampule contributor notes

## Safety

- Never run `kubectl` or `helm` without an explicit context.
- Local commands must pass through `scripts/require-local-context.sh`.
- The only accepted local context is `rancher-desktop`, backed by a loopback API server.
- Never add `AgentSession`, `Request`, `ExecutionAttempt`, or `Checkpoint` CRDs. Their durable truth belongs in PostgreSQL.

## Architecture boundaries

- Kubernetes runs the session API and the `ExecutionPool` operator.
- Execution nodes do not join Kubernetes. A node agent connects outward to the control plane.
- One customer session occupies one Firecracker microVM at a time.
- Harness output stays native; the platform does not translate Claude Code, Codex, Pi, or raw-process events.
- `/workspace` and `/session` are the durable checkpointed disks. Memory/CPU snapshots are not required for the first resume implementation.

## Development

- Keep M0 dependency-free outside the Go standard library.
- Run `make check`, then `make deploy`, then `make smoke`.
- Do not hide incomplete durability or Firecracker behavior behind fake implementations.

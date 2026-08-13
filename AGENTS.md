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
- `/workspace` is the durable session disk. Adapter-owned harness state belongs under its reserved workspace directory; native JSON is retained separately. Memory/CPU snapshots are not required for cold resume.

## Development

- Read and follow the applicable `.pi/skills/verify-*` skill before claiming a subsystem is verified.
- Run `make check`, then `make smoke`; use `make mvp-smoke` for any change that can affect the cross-boundary request lifecycle.
- Do not hide incomplete durability or Firecracker behavior behind fake implementations.

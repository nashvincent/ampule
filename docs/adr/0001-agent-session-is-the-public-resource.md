# ADR 0001: AgentSession is the public resource

- Status: Accepted
- Date: 2026-08-10

## Decision

The public durable resource is `AgentSession`. A session contains user `Request` records and may pass through multiple disposable `ExecutionAttempt` microVM incarnations.

The API is not a generic Firecracker, container, VM, or remote-shell API. It exposes session creation, requests, native output streaming, additional input, cancellation, pause, resume, close, and retained-data deletion.

Claude Code, Codex, Pi, and raw processes are adapters behind this resource. OCI images may be accepted as ingestion artifacts later, but `Container` is not the public abstraction.

## Consequences

- A stable session identity survives node loss and microVM replacement.
- Attempt identity and generation must never be confused with session identity.
- Generic `/exec`, `/files`, `/snapshots`, and `/messages` surfaces are excluded until concrete product requirements justify them.

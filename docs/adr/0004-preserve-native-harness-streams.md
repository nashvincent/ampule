# ADR 0004: Preserve native harness streams

- Status: Accepted
- Date: 2026-08-10

## Decision

Harness JSONL is streamed and optionally retained unchanged. The platform does not translate Claude Code, Codex, or Pi output into a universal event model.

A separate minimal lifecycle channel records only authoritative infrastructure facts, such as attempt assignment/loss and checkpoint commitment. Stream cursors are opaque to clients.

## Consequences

- Adapter upgrades do not require redesigning a universal event schema.
- Clients that understand a harness retain its full fidelity.
- Raw binary process streams may require a WebSocket transport later; SSE is sufficient for JSONL-oriented harnesses.

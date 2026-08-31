# ADR 0013: Bound and replay execution traffic

- Status: Accepted
- Date: 2026-08-31

## Context

Node commands and guest events cross fallible HTTP and VSOCK boundaries. A
lost command acknowledgement can cause redelivery. An unbounded native JSONL
record, output stream, request, or enrollment-challenge set can exhaust node,
database, or control-plane resources.

## Decision

The node retains one delivered command until its acknowledgement is durable.
Start and control operations are idempotent by command ID and payload digest;
the same command may repeat, while a changed payload under the same ID fails.

Guest and node event frames have the same 1,000,000-byte ceiling. Each Request
also has configurable native-output byte, event-count, and wall-time limits.
Crossing a limit records one authoritative lifecycle event, issues one
idempotent failure command, stops accepting further native output, and still
accepts terminal lifecycle records.

Native and platform lifecycle records are mirrored transactionally into one
ordered session replay table. Harness payloads remain native; this ordering is
not an event-normalization layer.

Enrollment challenges are one-per-claimed-identity and globally bounded.
Expired rows are removed in bounded scheduler batches.

## Consequences

- Ambiguous acknowledgements do not duplicate input or advance the poll loop.
- Oversized or endless output cannot grow memory or PostgreSQL without bound.
- Clients can replay native and lifecycle facts in their committed order.
- Limits are platform safety limits, not tenant quota or billing policy.


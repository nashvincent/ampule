# ADR 0006: Commit portable workspace checkpoints before completing a Request

- Status: Accepted
- Date: 2026-08-12

## Context

The first Ampule MVP reused a mutable ext4 workspace left on one execution
node. That proved that Pi and Claude Code can continue in replacement
microVMs, but it did not survive node loss and it made placement depend on a
particular machine.

For the first portable form, the useful durable state is the quiesced
`/workspace` filesystem. Harness-native state already lives below
`/workspace/.ampule`. CPU registers, guest RAM, and an in-flight harness
process are deliberately outside the Request-boundary recovery contract.

## Decision

After the guest flushes `/workspace` and emits `run.exited`, the node tears the
microVM down and uploads the closed ext4 image as one immutable,
content-addressed artifact. The artifact consists of:

- a deterministically compressed ext4 blob addressed by its SHA-256 digest;
- a strict JSON manifest addressed by its own SHA-256 digest; and
- a PostgreSQL checkpoint row that records the exact session, attempt, and
  generation fence.

`run.exited` does not complete the public Request. It moves the attempt to
`checkpointing`, reserves one checkpoint, and queues one `checkpoint.create`
command while the session and node remain busy. Only an atomic, fenced
checkpoint commit may advance `AgentSession.latest_checkpoint_id`, apply the
recorded terminal Request outcome, and release the session and node.

The node owns object-store configuration and credentials. Neither is carried
in a node command or guest message. Content-addressed uploads are idempotent:
the object key is derived from its digest and an existing object is accepted
only when its size and digest match. The manifest uploads after the blob, so a
published manifest never points at an upload the node has not completed. An
exact repeated database commit succeeds, a conflicting result fails, and the
session, attempt, node, and generation fences prevent a stale attempt from
replacing a newer restore point.

Before a later attempt boots, the scheduler includes the latest committed
manifest reference in `attempt.start`. The node downloads and verifies the
manifest and blob, materializes an immutable local cache entry, and creates a
fresh mutable workspace image from that exact entry. It never treats a dirty
per-session file left on the node as authoritative.

The local development Helm deployment uses a pinned MinIO image and
development-only static credentials. MinIO is not part of the production
architecture. Production execution nodes use an organization-owned S3 bucket
or compatible service through the same node-local storage interface, with
credentials supplied by the organization's node identity or secret delivery
mechanism.

## Failure semantics

- A rejected run never executed and therefore fails without a checkpoint.
- A transport-lost attempt is marked lost without checkpointing its potentially
  live or inconsistent disk. The previous committed checkpoint remains latest.
- A retryable upload failure leaves the command available for redelivery.
- A permanent checkpoint failure fails the Request and preserves the previous
  latest checkpoint.
- A corrupt local manifest or blob cache entry is deleted and fetched again.
  Downloaded bytes and the materialized ext4 must match their descriptors
  before the disk is used for boot.
- Ampule does not automatically rerun a lost Request because provider and tool
  side effects are not exactly-once. The client may submit another Request from
  the latest committed boundary.

## Consequences

- A terminal public Request means its workspace is durably restorable, not
  merely flushed on one execution node.
- Any compatible node can cold-resume the next Request.
- The full-image artifact is simple and measurable but uploads more bytes than
  changed-block layers. Layered or dirty-block checkpoints remain a later,
  compatible optimization of the manifest format.
- Pause remains a Request-boundary operation. Mid-process CPU/RAM restoration
  is still outside the MVP.
- Native harness JSONL remains in PostgreSQL and is not duplicated into the
  workspace artifact.
- Node-local manifests and blobs are a disposable verified cache. A serialized
  janitor evicts oldest immutable entries to filesystem low watermarks and an
  absolute byte cap, protects young and active artifacts, and fails toward
  retention when enumeration is incomplete.
- Objects uploaded before database commit can become unreferenced if an
  attempt loses its fence. Remote object-store retention and garbage
  collection must treat committed PostgreSQL checkpoint rows as reachability
  roots; that policy remains future work.

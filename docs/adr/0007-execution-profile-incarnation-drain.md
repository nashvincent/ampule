# ADR 0007: Pin execution compatibility and fence node processes

- Status: Accepted
- Date: 2026-08-13

## Context

Portable checkpoints remove the requirement that a session return to one
machine, but they do not make every execution node interchangeable. A node may
boot a different guest image, guest supervisor, VSOCK protocol, workspace
format, architecture, or harness version. Restoring a session on an
incompatible node can silently corrupt its state or change harness behavior.

The stable node ID used for placement is also not sufficient authority for
internal mutations. A restarted node-agent process can overlap with its
predecessor while commands, events, or checkpoint commits are in flight. If
both processes identify only as the same node, the old process can mutate the
new process's attempt.

Finally, node removal must stop new placement without interrupting a Request
that is still reaching its durable checkpoint boundary.

## Decision

### Immutable execution profile

Each node-agent process registers one sealed `ExecutionProfile`. It identifies
the compatibility-sensitive runtime inputs:

- architecture;
- guest-kernel content digest;
- guest image version and content digest;
- guest-supervisor version;
- guest protocol version;
- workspace format; and
- the installed version of every supported harness.

The profile revision is the SHA-256 digest of a canonical encoding of those
fields. The node derives it from its installed image manifest and the actual
guest image bytes at startup. A running node incarnation cannot change its
pool, architecture, or profile.

An `AgentSession` has no profile before its first placement. The scheduler
atomically pins the selected node's complete profile onto the session, copies
it onto the new `ExecutionAttempt`, and sends it in `attempt.start`. The node
rejects a start whose profile is absent, invalid, unsupported by the selected
harness, or not exactly equal to its local profile.

Every new version-2 checkpoint manifest contains the same complete profile.
Restore requires exact equality between the checkpoint profile and the local
node profile. Consequently the compatibility chain is explicit and durable:

```text
registered node profile
        ↓ first placement
AgentSession profile
        ↓ every placement
ExecutionAttempt profile
        ↓ checkpoint commit
checkpoint manifest profile
```

Exact equality is intentionally conservative. We may later introduce an
explicitly tested compatibility relation, but we will not infer compatibility
from a subset of fields or a human-readable version label.

Version-1 checkpoint manifests predate execution profiles. Ampule accepts
them only as a controlled upgrade path for existing pre-release data: a
compatible current node may restore the legacy workspace, and the next
successful Request emits a fully pinned version-2 checkpoint. Nodes never
create new version-1 manifests. Legacy acceptance is not a general bypass for
version-2 profile checks.

### Process-incarnation fencing

The node ID remains a stable scheduling identity. Each node-agent process also
generates a random, process-lifetime incarnation ID. Registration carries it
in both the body and the `X-Ampule-Node-Incarnation` header, and every internal
heartbeat, command claim/acknowledgement, native event, drain/offline request,
and checkpoint result carries the same header.

PostgreSQL records the current incarnation on the node and the incarnation
that owns each attempt. Every mutation checks both values. Once another
incarnation legitimately takes over a stale or offline node ID, calls from the
old process receive a terminal stale-incarnation response. The old process
exits and does not register again. An idle incarnation can be replaced
immediately. A fresh incarnation that owns an active attempt cannot be
silently replaced. A stale running attempt becomes lost; a checkpointing
attempt may be rebound so its already-quiesced workspace can finish the
durability boundary.

The incarnation ID is a fencing token, not a credential. Authenticated node
enrollment and transport security remain separate production requirements.

### Drain lifecycle

Execution nodes use four lifecycle states:

```text
ready ── claim ──> busy ── release ──> ready
  │                  │
  └── drain ──> draining <── drain
                       │
                       └── no active attempt ──> offline
```

- `ready`: eligible for new placement;
- `busy`: owns one active attempt;
- `draining`: ineligible for new placement, while an active attempt may still
  finish and commit its checkpoint; and
- `offline`: no placement and no active attempt.

A drain is idempotent. If the node is busy, it finishes or loses the fenced
attempt without becoming eligible again. Releasing the attempt leaves it
draining; only a drained node with no active attempt may move offline. Stale
reconciliation applies to both busy and draining nodes.

The node agent does not convert `SIGTERM` into this protocol. Process loss is
a hard-loss path. A maintenance or scale-in controller must request drain,
wait for the active Request and checkpoint to finish, mark the empty node
offline, and only then stop the process or host.

## Cross-node acceptance

Multi-node portability is not proven by restoring a second attempt on the same
machine. The acceptance proof uses two independent execution hosts with the
same sealed profile and a shared checkpoint store:

1. node A runs Request 1 and commits a workspace marker;
2. Ampule records node A's profile and incarnation on the session, attempt,
   and version-2 checkpoint manifest;
3. node A is drained and made unavailable;
4. node B starts without node A's mutable session disk or checkpoint cache;
5. Request 2 is placed on node B, downloads the committed artifact, and reads
   the marker; and
6. PostgreSQL proves distinct node IDs, incarnation IDs, and attempt IDs, the
   exact `restored_checkpoint_id`, one profile revision across the chain, a
   newer committed checkpoint, and no Firecracker process left behind.

Node-local cache reuse may improve speed, but it cannot be required for this
proof. PostgreSQL and the shared object store are the durable authorities.

## Consequences

- A session can move only among nodes that advertise exactly the runtime it
  was pinned to; incompatible nodes remain available for other sessions.
- Guest-image or harness upgrades create a new profile revision. Existing
  sessions continue on the old profile until a deliberate migration mechanism
  exists.
- A stable node ID can be reused safely after restart without granting the old
  process authority over the replacement.
- Draining supports host maintenance and scale-in without scheduling new work
  onto a node that is leaving.
- The scheduler may report no capacity even when hardware is idle if no node
  has the required profile. Queueing and autoscaling must therefore reason
  about demand per execution profile, not just aggregate node count.
- Exact profile pinning and process fencing reduce accidental incompatibility
  and stale-writer failures; they do not replace node authentication, tenant
  isolation, or checkpoint cryptographic provenance.

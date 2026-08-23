# Architecture

This file describes the implemented architecture. See
[roadmap.md](roadmap.md) for future work.

## System shape

```mermaid
flowchart TD
    Client["API / CLI / UI"] --> API["Session API"]
    API --> PG["PostgreSQL<br/>sessions, requests, attempts, events, leases"]
    Operator["Execution-pool operator<br/>slow infrastructure only"] --> Pool["ExecutionPool"]
    Node["Dedicated execution node<br/>outside Kubernetes"] -->|"outbound poll + heartbeat"| API
    Node --> Store["S3-compatible checkpoint store"]
    Node --> FC["Firecracker microVM<br/>one Request attempt"]
    FC -->|"VSOCK"| Supervisor["Guest supervisor"]
    Supervisor --> Harness["Pi / Claude Code / raw process"]
    Harness -->|"native protocol"| Relay["attempt-bound node relay"]
    Relay --> Gateway["organization gateway or provider"]
```

The local environment uses Rancher Desktop for the control plane, Lima for
execution nodes, and MinIO for the checkpoint store. This topology tests the
same control-plane, node, Firecracker, VSOCK, relay, and object-store
boundaries used by the product design.

## Resource and lifecycle model

```text
AgentSession
├── Request 1
│   └── ExecutionAttempt A ──> Checkpoint 1
└── Request 2
    └── ExecutionAttempt B restores Checkpoint 1 ──> Checkpoint 2
```

The scheduler pins the first selected node's sealed execution profile to the
session. Each later attempt must match that profile. The profile covers the
architecture, guest kernel and image, supervisor protocol, workspace format,
and harness versions.

An executed request has two terminal phases:

1. The guest process exits and syncs the workspace disk.
2. The node stops Firecracker, uploads the immutable blob and manifest, and
   atomically commits the checkpoint in PostgreSQL.

The request becomes terminal only after phase 2. A failed or lost upload does
not replace the prior committed checkpoint.

## Control plane and data plane

The session API owns lifecycle, scheduling, leases, and durable metadata.
PostgreSQL is authoritative for sessions, requests, attempts, native events,
nodes, and checkpoint pointers.

Autoscaling reads a repeatable aggregate of that same product truth. An
accepted Request is queued demand only while it has no Attempt; active phases,
node states, and slots are grouped by execution pool and immutable profile.
No process-local queue or Kubernetes object is allowed to override it.

The node moves workspace artifacts directly to the object store. Harness
output travels from the guest through VSOCK and is stored and replayed without
normalization. No Kubernetes custom resource exists for a session or microVM.

`ExecutionPool` is slow infrastructure configuration. The current operator
does not autoscale EC2 yet.

## Model access

The guest can reach only the node-local relay. The relay:

- binds a guest source address to one attempt and route revision;
- strips guest-provided authentication;
- injects node-owned upstream authentication;
- enforces the route's inference endpoint and model allowlist; and
- streams the native provider protocol without translation or retries.

The relay is not an Ampule model gateway. Tenant policy, broad quotas, and
usage accounting belong in the organization's existing gateway. Real upstream
secrets must not enter VSOCK, the guest, the workspace, or native event logs.

## Important invariants

1. One untrusted customer attempt runs in one microVM.
2. Tenant files are never host-mounted. `/workspace` is a guest block device.
3. A process exit is not a durable request completion.
4. Only a committed checkpoint can advance `latest_checkpoint_id`.
5. Restore verifies manifest, compressed object, and materialized disk digests.
6. A session restores only on an exact compatible execution profile.
7. Every node mutation is fenced by node ID and process incarnation.
8. A draining node receives no new work.
9. Node process termination is a hard-loss path. A controller must drain,
   wait, mark offline, and then stop the host.
10. The guest receives no real model or object-store credential.
11. Guest network access fails closed to the assigned relay path.
12. Kubernetes stores slow infrastructure intent, not interactive session truth.
13. Harness-native JSONL remains native JSONL.
14. Automatic re-run after a lost request is forbidden because provider and
    tool side effects are not exactly-once.
15. Every internal node call negotiates one exact shared protocol version
    before its body is read or state can change.
16. Autoscaling demand comes from PostgreSQL; a provisioning Attempt is never
    counted again as a queued Request.
17. Node-local checkpoint cache entries are disposable; eviction never changes
    the committed restore pointer or deletes remote objects.

The decisions behind these rules are in [adr/](adr/). Start with
[ADR 0006](adr/0006-portable-content-addressed-workspace-checkpoints.md) and
[ADR 0007](adr/0007-execution-profile-incarnation-drain.md).
Internal node wire compatibility and its coordinated upgrade rule are defined
by [ADR 0008](adr/0008-version-the-internal-node-protocol.md).
Capacity signals and metric-cardinality rules are defined by
[ADR 0009](adr/0009-database-backed-capacity-signals.md).

## Present trust boundary

Process incarnation IDs prevent stale node processes from mutating current
work. They are not credentials. The internal node HTTP routes do not yet have
cryptographic node enrollment or mTLS. Treat the local deployment as a
development system, not a production security boundary.

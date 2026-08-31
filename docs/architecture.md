# Architecture

This file describes the implemented architecture. See
[roadmap.md](roadmap.md) for future work.

## System shape

```mermaid
flowchart TD
    Client["API / CLI / UI"] --> Public["Public session listener"]
    Public --> API["Session control plane"]
    API --> PG["PostgreSQL<br/>sessions, requests, attempts, events, leases"]
    Operator["Execution-pool operator<br/>slow infrastructure only"] --> Pool["ExecutionPool"]
    Node["Dedicated execution node<br/>outside Kubernetes"] -->|"authenticated outbound poll + heartbeat"| NodeAPI["Private node listener"]
    NodeAPI --> API
    Operator --> Ops["Cluster-only ops listener<br/>demand + metrics"]
    Ops --> API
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

Successful completion requires phase 2. Normal exited-process finalization
also waits for that commit. Infrastructure loss or checkpoint failure can
terminalize a request as failed without a new checkpoint; neither replaces
the prior committed restore point.

## Control plane and data plane

The session API owns lifecycle, scheduling, leases, and durable metadata.
PostgreSQL is authoritative for sessions, requests, attempts, native events,
nodes, and checkpoint pointers.

Autoscaling reads a repeatable aggregate of that same product truth. An
accepted Request is queued demand only while it has no Attempt; active phases,
node states, and slots are grouped by execution pool and immutable profile.
No process-local queue or Kubernetes object is allowed to override it.

The node moves workspace artifacts directly to the object store. Harness
output travels from the guest through VSOCK and is stored without
normalization. Native records and the platform's small lifecycle channel are
transactionally mirrored into one ordered session replay stream. No
Kubernetes custom resource exists for a session or microVM.

A node keeps ownership of a delivered command until its acknowledgement is
durable. Start and control side effects are idempotent by command ID and
payload digest. Guest and node event frames share a 1,000,000-byte maximum;
per-Request output bytes, event count, and runtime are also bounded. See
[ADR 0013](adr/0013-bound-replayable-execution-traffic.md).

`ExecutionPool` is slow infrastructure configuration. For the AWS provider,
the operator reads one fresh PostgreSQL demand snapshot, authenticated node
inventory, server-owned fleet identity, and exact ASG observation per pass. A
pure capacity planner returns the next durable status and at most one ordinary
scaling action. A separate lifecycle planner can return a bounded batch of
exact-target operations. The operator writes status with Kubernetes UID and
resource-version preconditions before applying either kind of action.

Scale-out can only raise an absolute ASG desired capacity. Scale-in is a
write-ahead operation bound to one node ID, incarnation, and EC2 instance. It
retires the incarnation, waits for active work to finish, marks it offline,
and then uses targeted instance termination. A permanent retirement tombstone
fences replacement incarnations. Operational inventory includes live nodes
and batched exact offline recovery targets; unrelated historical tombstones
cannot crowd out lifecycle recovery evidence.

The controller replaces an InService instance that fails to register after a
bounded grace period without reducing desired capacity. Ordinary scaling
holds on stale, truncated, mismatched, or unverifiable evidence. Independently
verified exact-target lifecycle recovery can continue when generic demand or
inventory cannot support a capacity decision. A pool-specification change
cannot resume an operation recorded under an older generation.

The control-plane process has three non-overlapping handlers. The public
listener exposes product APIs, the private node listener exposes authenticated
node lifecycle, and the cluster-only operations listener exposes aggregate
demand and metrics. A route is mounted in exactly one trust zone.

In the local lab, a root-only systemd credential bootstraps one node process.
The control plane issues a short-lived signed credential bound to the node ID,
pool, incarnation, and internal protocol. Every later node call verifies those
claims before reading a mutation body; PostgreSQL also checks the signed pool
against the registered incarnation. HTTPS is the default. Plain HTTP is an
explicit Rancher Desktop/Lima exception. See [ADR 0010](adr/0010-authenticate-the-private-node-control-plane.md).

On AWS, the private listener first issues a one-use PostgreSQL challenge. The
execution host signs it into a 60-second regional STS identity proof using its
built-in EC2 instance identity role. The control plane replays only that exact
constrained request, then uses its own AWS identity to inspect EC2 and Auto
Scaling. Account, region, instance, ASG, AMI, health, and optional immutable
launch-template revision determine the canonical node ID and execution pool.
Caller-supplied node and pool fields are only consistency checks.

AWS termination hooks use a 300-second heartbeat timeout and `ABANDON` with
retention enabled. The operator persists every exact lifecycle target before
fencing it, heartbeats pending targets with bounded concurrency, and retains a
host if graceful drain exceeds its deadline. A retained instance is not safe to
terminate merely because the deadline expired: its durable registration fence,
active work, and exact identity must still be resolved. The initial envelope is
32 desired hosts and at most 64 observed instances/lifecycle records per pool.
One host runs one active microVM.

## AWS deployment package

Terraform owns private RDS, SSE-KMS S3, Pod Identity roles, launch templates,
and non-EKS Auto Scaling Groups. Helm owns the EKS control plane and its private
TLS node listener. The server selects the session's default execution pool;
public request fields cannot redirect placement to another fleet.

The generic AMI contains pinned binaries and guest assets, not credentials.
At boot, a small privileged helper prepares jailed Firecracker processes and
proves their cgroups empty before cleanup. The node and relay run as separate
unprivileged services. Startup rejects unresolved orphan processes before the
node registers ready. The shared EC2 instance profile has checkpoint-only
authority and cannot read model secrets. See
[ADR 0012](adr/0012-package-the-aws-execution-plane.md) and
[ADR 0014](adr/0014-keep-model-secrets-out-of-the-shared-host-role.md).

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
AWS v1 can use a private gateway with `authentication.type: none`. It does not
grant the shared host role permission to fetch static provider keys; isolated
AWS credential delivery is future work.

## Important invariants

1. One untrusted customer attempt runs in one microVM.
2. Tenant files are never host-mounted. `/workspace` is a guest block device.
3. A process exit is not a durable request completion.
4. Only a committed checkpoint can advance `latest_checkpoint_id`.
5. Restore verifies manifest, compressed object, and materialized disk digests.
6. A session restores only on an exact compatible execution profile.
7. Every node mutation is authenticated and fenced by node ID, execution
   pool, process incarnation, and internal protocol.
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
18. Public, node, and operations routes are mounted on separate listeners.
19. Bootstrap and node access credentials never enter guest, workspace,
    checkpoint, command, event, process environment, or log data.
20. An AWS enrollment challenge is single-use, policy-revision-bound, and
    consumed before proof replay; request node and pool fields grant no
    authority.
21. Every infrastructure mutation follows a durable exact-target operation or
    an absolute scale-out plan written before the mutation.
22. Generic desired-capacity decreases are forbidden; scale-in terminates one
    freshly verified ASG member.
23. A retirement tombstone fences every future incarnation of that node, and
    historical tombstones cannot make operational inventory incomplete.
24. The CR's AWS identity must equal the server-owned fleet catalog before the
    operator obtains or mutates AWS state.
25. One operator replica is the safe contract until leader election exists.
26. A command is not released for another poll until its acknowledgement is
    durable; repeated side effects are keyed by command ID and payload digest.
27. Native event frames, per-Request output, and Request runtime are bounded.
28. Native and lifecycle records share a committed replay order without
    changing harness payloads.
29. Generic demand failure blocks ordinary capacity changes but never blocks
    recovery for an already-known termination lifecycle target.
30. AWS database connections require verified-full TLS and the mounted CA.
31. The shared execution-host role cannot read model credentials.

The decisions behind these rules are in [adr/](adr/). Start with
[ADR 0006](adr/0006-portable-content-addressed-workspace-checkpoints.md) and
[ADR 0007](adr/0007-execution-profile-incarnation-drain.md).
Internal node wire compatibility and its coordinated upgrade rule are defined
by [ADR 0008](adr/0008-version-the-internal-node-protocol.md).
Capacity signals and metric-cardinality rules are defined by
[ADR 0009](adr/0009-database-backed-capacity-signals.md).
[ADR 0010](adr/0010-authenticate-the-private-node-control-plane.md) defines
node authentication, listener isolation, and the local transport exception.
[ADR 0011](adr/0011-reconcile-aws-execution-pools-with-exact-target-operations.md)
defines the autoscaling authority, write-ahead operation, and targeted
termination rules.
[ADR 0013](adr/0013-bound-replayable-execution-traffic.md) defines command
replay and traffic bounds.
[ADR 0014](adr/0014-keep-model-secrets-out-of-the-shared-host-role.md) defines
the AWS model-credential boundary.

## Present trust boundary

The local node boundary has cryptographic enrollment and short-lived
authorization, but its bootstrap is a development PSK and its private listener
uses an explicit plaintext exception. Static EC2 identity documents are not
accepted because they are replayable. Challenge-bound AWS identity and
server-derived fleet admission are implemented and covered by a fake-AWS
failure matrix. AWS pool reconciliation is also fake-client and locally
verified. The lifecycle-hook fallback, production Helm profile, Terraform
modules, and AMI build are implemented with local contract tests. None has
passed the real EC2 release proof. Static packaging checks are not proof of
nested KVM, IAM, TLS reachability, or retention behavior on AWS. See
[current state](current-state.md) for the acceptance boundary.

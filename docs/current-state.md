# Current state

Last updated: 2026-08-23
Source commit: `842d6ab` (`feat: add AWS execution pool reconciliation`)

This file is the only status source of truth.

## VERIFIED

### Core session and microVM lifecycle

- Durable `AgentSession`, `Request`, and `ExecutionAttempt` records exist in
  PostgreSQL.
- One request boots one Firecracker microVM on an external execution node.
- VSOCK carries run control and native harness records.
- SSE replays native records without a shared harness-event schema.
- Input, cancellation, pause, and request-boundary resume work locally.

### Harnesses

- Raw Linux processes run inside the guest.
- Pi 0.84.1 runs in JSON mode and resumes native state from `/workspace`.
- Claude Code 2.1.227 runs as headless `claude -p --output-format stream-json`
  and resumes its native session from `/workspace`.
- Strict local model mocks prove full prior conversation history on resume.

### Secretless model relay

- An attempt-bound node relay serves the harness's native protocol.
- It strips guest authority and injects a systemd credential.
- It restricts methods, paths, models, rate, concurrency, and TAP access.
- Real guest probes prove that direct host services and old model ports are
  unreachable.

### Portable checkpoints

- Commit `32c1852` introduced full ext4, content-addressed checkpoints.
- The node publishes the compressed object before the immutable manifest.
- The database commit is the request durability boundary.
- Cold restore repairs a corrupt local cache from shared object storage.
- Checkpoint secrets are absent from guest, event, command, and workspace data.

The runtime proof passed with session
`ses_44b16deaad584987b3fb632bd7f7b19a`. It produced checkpoints
`chk_712c1f1576cb49ceb7d240bfe10ed2da` and
`chk_3d505f9707fc4c11b93457282e12d704` on distinct attempts.

### Multi-node execution foundations

- Commit `fc9ce37` added exact execution profiles, node incarnations, drain and
  offline states, compatible placement, and cross-node restore.
- A real two-Lima proof stopped node A. Node B started without node A's mutable
  workspace or cache and restored the committed object from shared MinIO.
- The database proved distinct nodes, incarnations, attempts, the exact restore
  pointer, one profile revision, and a newer checkpoint.

The runtime proof passed with session
`ses_2cf9090035d94e12a9049ff1b413f347`, attempts
`att_e8191eb5709a4deaa1496e15ccb72d89` on `local-lima` and
`att_606ce16dad784b7b862285bd5578ed7f` on `local-lima-b`, and checkpoints
`chk_64f0a03d98484e63bd1d2efc0421a7f0` and
`chk_bcdf9c19a7a84555a3320b7b11b6f48f`.

After final fencing fixes, these gates passed:

```sh
make check
make helm-check
make raw-smoke
make pi-smoke
make claude-code-smoke
make model-relay-smoke
make checkpoint-smoke
make two-node-smoke
go test ./internal/nodeagent ./internal/controlplane ./internal/store/postgres ./internal/executionprofile
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres -run 'Postgres$' -count=1 -v
```

The raw, Pi, and Claude commands prove their separate harness lifecycles. The
relay command repeats those flows with credential and network-boundary checks.
The checkpoint command proves object-store cold restore. The two-node command
proves restore after node A is unavailable and node B starts without A's local
state.

The real PostgreSQL suite includes legacy migration, concurrent idempotency,
incarnation and drain fencing, compatible placement, head-of-line scheduling,
and portable cold restore.

### Internal node protocol v1

- Commit `328fca4` replaced duplicate control-plane and node-agent wire structs
  with one checked-in typed contract.
- Every internal node request and response negotiates the exact protocol
  version. Missing, conflicting, or unsupported versions fail with `426`
  before request decoding or state mutation.
- Node incarnation fencing remains separate from authentication. The
  coordinated pre-release upgrade rule is recorded in
  [ADR 0008](adr/0008-version-the-internal-node-protocol.md).
- An idle agent now drains and offlines itself on shutdown, so a service
  restart cannot leave its old incarnation schedulable.

The live proof deployed both sides, observed the `426` boundary, and passed
raw-process, Pi, Claude Code, model-relay, and portable-checkpoint flows. The
portable cold-repair run used session
`ses_bf9ece676d1b4ef58b3889c8fcfa722b`, attempts
`att_8b4d0f5205b54eb28f067c0c95f25f94` and
`att_86a8711db43945a4beeeb72280c93b25`, and checkpoints
`chk_8d2ec96b51c94b219e49318b8f497d8d` and
`chk_9f5fc56fdd044691868e7a52deffd56e`.

Additional gates passed:

```sh
go test -race ./pkg/protocol/node/v1 ./internal/controlplane ./internal/nodeagent
make check
make helm-check
./scripts/verify-model-relay.sh
make checkpoint-smoke
```

The relay proof includes the raw-process, Pi, and Claude Code flows.

### Capacity and control-plane observability

- Commit `48dba78` added a repeatable-read demand snapshot grouped by execution
  pool and exact profile revision at `GET /internal/v1/capacity/demand`.
- Zero-node Sessions use the explicit `unassigned` profile until a compatible
  node pins the runtime. Only accepted Requests without an Attempt count as
  queued demand.
- `/metrics` publishes queue age, active Attempt phases, node states,
  registered and eligible slots, scheduler outcomes, and cumulative lifecycle
  duration histograms.
- Metric labels are limited to pool, profile, finite state/phase, and finite
  outcome values. Product and node identities are excluded.

The real PostgreSQL suite proved zero-node queued demand and the transition to
one provisioning Attempt without double counting. The live proof ran session
`ses_a8a0ff29ecb64a7191aa5de4527bc4e7` through attempts
`att_e7d2f17205a44399a58ba7e06235a501` and
`att_e5152a0a5c1f4fde8c97546b8dcc2d09`, then passed:

```sh
go test -race ./internal/telemetry ./internal/controlplane ./internal/store/postgres
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres -run 'Postgres$' -count=1 -v
make check
make helm-check
make capacity-smoke
```

### Bounded checkpoint caches and node metrics

- Commit `4f004ea` added startup and periodic cache GC with filesystem high
  and low watermarks, a separate absolute byte cap, minimum age, and
  exponential backoff after errors or shortfalls.
- GC shares the artifact manager lock with upload and materialization. It can
  evict only validated immutable cache paths and abandoned partial downloads;
  active, young, symlinked, and unknown-format files are retained.
- Incomplete filesystem inspection deletes nothing. A startup shortfall keeps
  the node from registering ready.
- A loopback-only node metrics endpoint reports checkpoint upload/restore
  duration, hit/miss/repair outcomes, GC outcomes, cache bytes, and eviction
  counts with bounded labels.

The live proof corrupted and repaired a checkpoint cache, then installed one
old sparse cache-only object above the local 1 GiB cap. Restarting the idle node
removed exactly that object, preserved the mutable workspace and remote store,
re-registered ready, and emitted the expected metrics. It passed with session
`ses_e2e04949673b47339d7b27a1c9a7fd74`, attempts
`att_0ba3dabe3efe4c22bea42127f8301022` and
`att_cfb4b583cd744bc2b82fca64302398d8`, and checkpoints
`chk_d431bcabdbd14d6ebd94df6afc306980` and
`chk_1ee9185982f94c648bdb3415e0ec9b06`:

```sh
go test -race ./internal/checkpointartifact ./internal/telemetry ./internal/nodeagent
make check
make helm-check
make checkpoint-smoke
```

### Private node-control foundation

- Commit `3e8527d` split the control-plane process into a public session
  listener, private node listener, and cluster-only operations listener.
- The public listener cannot route node or operations requests. The node
  listener cannot route product or operations requests.
- Local nodes enroll from a root-only systemd credential file. The control
  plane issues a five-minute HMAC credential bound to node, pool, incarnation,
  and protocol; the node retains it only in memory and renews it at 80% of its
  relative lifetime.
- Missing, duplicate, forged, expired, wrong-node, wrong-incarnation, and
  wrong-pool credentials fail before mutation bodies are read. PostgreSQL
  authorizes the signed pool against the registered incarnation.
- Signing keys support staged overlap and retirement by key ID. Node clients
  do not follow redirects and support an explicit private CA. The server
  requires TLS unless the local insecure switch is deliberately enabled.
- Static EC2 identity documents are not accepted because they are replayable.
  The Helm chart fails closed when the local profile is disabled until the AWS
  challenge, fleet-admission, and TLS profile exists.

The live security proof restarted an idle Lima agent, observed a new enrolled
incarnation in PostgreSQL, rejected public/internal route overlap and forged
credentials, and found neither the bootstrap value nor an Ampule token in
unit data, environments, logs, attempts, or workspaces. A real raw-process run
then passed with session `ses_c1c136d6209a4cc0a63914569ce66af9` and attempts
`att_74cfa360c55f465c81f732af93d1ee70` and
`att_3c00f370543144e0ba1b748ebbe135b8`.

The authenticated two-host proof retired node A through its own credential,
restored on node B, and passed with session
`ses_d657e956e8fa4f95b263da2ae9ca0f85`, attempts
`att_55105056523b407c96cc7d5e22443b5c` and
`att_91ce0d31f9e54f19a9eea2a298319eb6`, and checkpoints
`chk_ce66abbbb754498c866d65d340d4559f` and
`chk_f3e07b5525c54e78a3e70561fbeab4cd`.

These gates passed:

```sh
go test -race ./internal/nodeauth ./pkg/protocol/node/v1 ./internal/controlplane ./internal/store/postgres ./internal/nodeagent
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres -run 'Postgres$' -count=1 -v
make check
make helm-check
make node-security-smoke
make raw-smoke
make capacity-smoke
make two-node-smoke
```

### AWS execution-pool reconciliation foundation

- Commit `842d6ab` extends `ExecutionPool` with one externally managed AWS
  Auto Scaling Group and a pure, deterministic capacity planner.
- Scale-out uses durable PostgreSQL demand and absolute desired-capacity
  increases. Scale-in persists an exact node, incarnation, and instance
  operation before it retires, offlines, or terminates anything.
- Retirement is a durable fence. Replacement incarnations cannot rejoin after
  retirement, and crash recovery retains the exact offline target without
  returning unrelated historical tombstones to the operator.
- Old unregistered instances are replaced after a bounded registration grace
  period. A changed `ExecutionPool` specification permanently holds an older
  in-flight operation instead of applying it under new intent.
- The AWS adapter revalidates the exact account, region, ASG ARN, ownership
  tag, immutable launch template, instance membership, launch time, and
  scale-in protection before each mutation. It cannot reduce generic desired
  capacity.
- The operator authenticates to a cluster-only API with a rotatable file
  credential. The server-owned fleet catalog, rather than the CR alone,
  authorizes the ASG identity used for reconciliation.
- Helm enforces one operator replica, mounts the credential with non-root
  permissions, and uses an explicit CRD server-side upgrade before deployment.

The fake AWS, controller, planner, authentication, and crash-recovery suites
passed. The real PostgreSQL suite included 501 unrelated historical
tombstones and proved that only the exact offline recovery target remains in
operational inventory. The local deployment preserved the existing
Firecracker lifecycle and node-security boundary:

```sh
go test -race ./... -count=1
make check
make helm-check
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres -run 'Postgres$' -count=1 -v
make deploy IMAGE_TAG=aws-operator-final
make smoke
make capacity-smoke
make node-security-smoke
```

The raw-process proof used session
`ses_f597867d57774c9481a32933353ab676` and attempts
`att_796d41af5d044e37af464de55707b28c` and
`att_524090303ca843d1aeb6f2b1852a8f57`.

## IMPLEMENTED

- The `ExecutionPool` CRD and operator reconcile static local infrastructure.
- Commit `f62283e` implements the AWS workload-enrollment core. A node requests
  a 60-second PostgreSQL challenge, reads only the built-in EC2 instance
  identity credentials from IMDSv2, and returns a challenge-bound regional STS
  proof. The verifier derives the canonical node and pool from exact live EC2
  and Auto Scaling evidence against a revisioned server-owned catalog.
- The fake-AWS matrix covers malformed, stale, replayed, redirected, wrong
  account, wrong principal, wrong region, wrong ASG, wrong AMI, wrong launch
  template, wrong lifecycle, and unavailable AWS paths. A real PostgreSQL race
  allowed exactly one of 16 concurrent challenge consumers.
- The updated control plane passed the authenticated local node security proof
  and a two-attempt raw Firecracker regression. The latter used session
  `ses_cbccfe0be6764f809e1451bf5bbc45d1` and attempts
  `att_c3b43b2d4c9a4f9f8ff2265319ea173e` and
  `att_a89c063688bf4f30a49993cadc50446e`.

These gates passed:

```sh
go test -race ./internal/nodeauth ./pkg/protocol/node/v1 ./internal/controlplane ./internal/store/postgres ./internal/nodeagent -count=1
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres -run 'Postgres$|EnrollmentChallengePostgres$' -count=1 -v
make check
make helm-check
make node-security-smoke
make raw-smoke
```

- Rolling node/control-plane upgrades are not implemented. Pre-release
  upgrades use the coordinated drain-and-replace procedure in ADR 0008.

## IN PROGRESS

- The execution-host AMI, AWS infrastructure module, production Helm profile,
  lifecycle-hook fallback, and executable ephemeral-AWS proof are claimed on
  `feat/aws-production-package`. None is verified yet.

## PLANNED

- Production Helm, AMI, and infrastructure-as-code packaging.
- Real EC2 enrollment and ASG reconciliation proof, including controller
  workload identity, private TLS, and lifecycle-hook fallback. The code paths
  exist, but neither has been release-verified against a real AWS fleet.
- A Codex harness adapter and tests against a real organization gateway.

See [roadmap.md](roadmap.md) for order and dependencies.

## Production blockers

- AWS enrollment and fleet admission have not passed a real EC2 proof. The
  production private TLS profile is not implemented. The local bootstrap and
  plaintext exception remain deliberately unusable as production identity.
- AWS reconciliation has passed fake-client and local control-plane proofs,
  not a real ASG mutation. Forced external scale-in has no lifecycle-hook
  fallback yet.
- There is no execution-host AMI pipeline, Terraform/OpenTofu module, RDS
  profile, production S3/KMS policy, or proven EKS workload identity.
- Each node supports one active microVM. The guest IP, TAP, and VSOCK setup are
  not a multi-slot host design.
- Full ext4 checkpoints have no remote object-store retention or garbage
  collection.
- Local proofs use deterministic Pi and Anthropic mocks, not a real upstream.
- Tenant identity, tenant quotas, and tenant isolation are not implemented.
- There is no PTY, binary stream, or mid-request approval protocol.

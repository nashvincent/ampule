# Current state

Last updated: 2026-08-31
Source commit: `0904656` (`fix: harden execution recovery boundaries`)

This is the status source of truth. **The local execution plane is verified;
the AWS package is statically verified but has not run on AWS.** No AWS
account was used for this milestone.

## VERIFIED

### Local execution plane

- Durable `AgentSession`, Request, ExecutionAttempt, checkpoint, lease, and
  replay state lives in PostgreSQL. Kubernetes stores only slow pool intent.
- Raw process, Pi 0.84.1, and Claude Code 2.1.227 run headlessly in one
  disposable Firecracker microVM per request.
- Native harness JSONL passes through unchanged. Platform lifecycle records
  share one durable, ordered session replay stream with native records.
- Input, cancellation, pause/resume, and native harness continuation work
  across replacement microVMs.
- Full ext4 workspaces use immutable, content-addressed object-store blobs and
  manifests. Restore verifies all digests and the exact execution profile.
- Incarnation fencing, drain/offline, bounded node-local caches, and true
  cross-node cold restore are implemented.
- The attempt-bound relay strips guest authentication, applies route/model
  restrictions, and keeps relay credentials out of the guest, workspace,
  checkpoint, event stream, and process environment.
- Node enrollment, short-lived authorization, signing-key rotation, public /
  private / operations listener separation, and the local static pool are
  verified.

`make mvp-smoke` passed on 2026-08-31 with guest/supervisor v0.7.3. It proved
raw-process lifecycle, Pi and Claude Code native continuation, relay/firewall
isolation, credential absence, object-store cache repair, lifecycle replay
ordering, and forced checkpoint-cache GC.

| Harness | Session | Distinct attempts |
| --- | --- | --- |
| Raw process | `ses_cf477de45e5f41e6bd86e408e4606d26` | `att_870a4635349945ff92d4788b0726f23c`, `att_f49664aad1264ac1903a5b854d297630` |
| Pi | `ses_9d4f3821ef93473ca56aa8b267a606bd` | `att_6298e403e1424d2fad89d95e59ebfa9a`, `att_56287af06a6944d797d8a72a68043694` |
| Claude Code | `ses_25345a65323c4266a861328b6a24c893` | `att_763fccd959404c829aa75d860ca9852b`, `att_a28fa8fcd9f549b7b96582576b1536c0` |

The portable-checkpoint phase used session
`ses_e231814ccddd4e92a98787facb524b86` and committed checkpoints
`chk_b606a88cffc94acdba5e5bf64774d8e5` and
`chk_ee8ff967a15c41cdaae896c59b3a20a6`.

`make two-node-smoke` then retired node A and restored its exact remote
checkpoint on node B, which had neither the workspace nor cache object. It
verified placement, profile, incarnation, restore identity, checkpoint
advance, and process cleanup:

- Session: `ses_205a1ef092984c23bae8f1892f918f49`
- Nodes: `local-lima`, `local-lima-b`
- Attempts: `att_92ce2e7615f84fa28f8ff4ed96af18e7`,
  `att_423f91abd7df40aca6b70217ff7053ee`
- Checkpoints: `chk_869689b4b56d4f1284a71193b3d8878c`,
  `chk_dec6d05e60fa42d4898c80607f654a70`

`make node-security-smoke` also passed. These are local runtime proofs, not an
AWS claim.

### Correctness and resource bounds

The adversarial remediation added and verified these contracts:

- A delivered node command remains owned until its acknowledgement is
  durable. Replayed start/control commands are idempotent by command ID and
  payload digest.
- Guest and node event frames are capped at 1,000,000 bytes. A request is
  bounded by configurable native-output bytes, event count, and wall time;
  exceeding a limit durably fails the attempt without unbounded persistence.
- Enrollment challenges are one-per-claimed-identity, globally bounded,
  expired in bounded batches, and consumed once.
- A replacement incarnation may adopt a checkpointing attempt only when its
  pool and complete execution profile match the session and attempt.
- AWS termination-hook recovery continues for exact known targets when the
  generic demand snapshot is unavailable; ordinary scaling remains blocked.
- AWS session-api startup rejects database URLs that do not use exactly
  `sslmode=verify-full` and the configured non-empty CA file.
- The shared execution-host instance profile has checkpoint-only S3/KMS
  authority. Terraform rejects model-secret ARNs because every host process
  can obtain the same profile credentials through IMDS.

The real local PostgreSQL suite passed 20 named tests on 2026-08-31:

```sh
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres \
  -run 'Postgres$' -count=1 -v
```

It covers enrollment races and cleanup, output/runtime limits, scheduling,
node fencing, inventory overflow, migrations, profile-compatible restore, and
ordered native/lifecycle replay.

### AWS static contracts

`make aws-package-check` passed on 2026-08-31. It ran all Go tests and vet,
guest/mock tests, shell and context checks, fail-closed Helm rendering,
Terraform format/validation and mock-provider tests, AMI package checks,
Linux/amd64 cross-builds, offline AWS-proof fixtures, and race tests.

The checks prove, among other things:

- scale-to-zero ASG and exact-target lifecycle plans;
- bounded heartbeat, retention, and fenced retained-instance cleanup;
- immutable image/profile inputs and private node TLS configuration;
- verified-full PostgreSQL configuration in the AWS Helm profile; and
- no Secrets Manager action in the shared execution-host role.

Packer 1.14.3 with Amazon plugin 1.8.2 also passed full validation for the
v0.7.3 template against synthetic inputs in a network-disabled container. This
proves configuration preparation only. An actual x86_64 AMI build and the real
AWS proof remain release gates.

## IMPLEMENTED

The following exists but lacks its complete AWS acceptance proof:

- Challenge-bound STS enrollment with server-derived account, region, ASG,
  AMI, launch-template, node, and pool admission.
- Exact-target ASG reconciliation: scale-out from zero, registration timeout
  replacement, drain, lifecycle heartbeat, fail-safe retention, and recovery.
- A bounded first fleet: at most 32 desired hosts, one microVM per host, eight
  concurrent lifecycle mutations, and one operator replica.
- AWS Helm with external PostgreSQL/S3, private TLS node service, immutable
  images, Pod Identity, mounted database CA, and server-owned placement.
- Terraform for private Multi-AZ RDS, SSE-KMS S3, checkpoint-only execution
  IAM, Pod Identity, and protected non-EKS EC2 Auto Scaling Groups.
- Pinned Packer inputs, checksum/SBOM/provenance generation, KVM preflight,
  and a jailed Firecracker helper.
- A guarded destructive AWS proof and
  [deployment runbook](aws-production-runbook.md).

AWS v1 can call a private organization LLM gateway configured with
`authentication.type: none`. Static provider keys are supported by the relay
contract and local runtime, but the AWS package intentionally does not fetch
them through the shared host instance profile.

## IN PROGRESS

No work is currently claimed. The remediation milestone is ready to merge.
The real AWS acceptance gate is deferred because no authorized disposable
account is available.

## PLANNED

- Isolated model-credential delivery for AWS, without adding an Ampule model
  gateway or exposing provider keys through the shared host role.
- Build the v0.7.3 x86_64 AMI and run the guarded AWS release proof in an
  explicitly authorized disposable account.
- Codex adapter, tenant authentication/admission, real-gateway compatibility,
  remote checkpoint retention, and richer interactive input.
- Incremental checkpoint layers only after measurement.

See [roadmap.md](roadmap.md) and
[contribution-map.md](contribution-map.md).

## Production blockers

- No real EC2/ASG/EKS proof: nested KVM, enrollment, TLS, scale-to-zero,
  lifecycle retention, and cross-host S3 restore are unverified on AWS.
- No v0.7.3 x86_64 AMI build or signed release artifacts.
- AWS static-header/provider-key delivery has no isolated credential source;
  the shared instance profile is deliberately forbidden from reading it.
- No tenant authentication, ownership, or admission contract.
- No real upstream gateway/provider acceptance run; harness proofs use mocks.
- One active microVM per host and one operator replica.
- Full ext4 checkpoints have no remote retention/GC or incremental layers.
- No PTY/binary transport or mid-request approval protocol.

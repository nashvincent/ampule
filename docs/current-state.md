# Current state

Last updated: 2026-08-26
Source commit: `39b6157` (`fix: verify AWS proof against real response contracts`)

This is the status source of truth. **The local prototype is verified; the AWS
package is not runtime-verified.** No AWS account is available for this
milestone. Static checks do not establish production readiness.

## VERIFIED

### Local execution plane

- Durable sessions, requests, attempts, leases, and checkpoint pointers in
  PostgreSQL; no per-session Kubernetes resources.
- One disposable Firecracker microVM per request, versioned VSOCK control,
  native output replay, input, cancellation, and request-boundary pause/resume.
- Raw process, Pi 0.84.1 JSON-mode, and Claude Code 2.1.227 headless adapters.
  Resume proofs use deterministic model mocks, not a real provider.
- Attempt-bound node relay with credential injection, native protocol
  pass-through, model/path restrictions, and fail-closed guest networking.
- Content-addressed full ext4 checkpoints. Successful request completion waits
  for its immutable blob and manifest to commit. Infrastructure loss or
  checkpoint failure preserves the previous restore point. Restore verifies
  digests and the exact sealed execution profile.
- Cross-node cold restore, incarnation fencing, drain/offline states, and
  bounded disposable node-local checkpoint caches.
- Separate public, private-node, and cluster-operations listeners; local
  enrollment, short-lived node authorization, and signing-key rotation.
- Database-backed demand, bounded metrics, and the local static pool operator.

The latest local regression passed `make smoke`, `make capacity-smoke`, and
`make node-security-smoke` on 2026-08-26. It exercised real Firecracker workspace restore, stdin,
cancellation, replay, and pause/resume:

- Session: `ses_3e4b9f691bcb4c728e61896abf4e6ce6`
- Attempts: `att_8a3e53d7901943c0987e8fe9e7a40046`,
  `att_ec444589ddfa44f98fdc95d47d976bc3`

The rebuilt node passed `make mvp-smoke` on 2026-08-26. Its relay phase proved
native history on the second attempt, firewall restrictions, and
credential-absence checks (`Ampule model relay verified`):

| Harness | Session | Distinct attempts |
| --- | --- | --- |
| Raw process | `ses_23f5b9d80d4743128cd5b281c2887881` | `att_58de293b99f542928d4656a757ba37fc`, `att_c0b1ee5e411f48e8be4a486856f6a1af` |
| Pi | `ses_0aedb6e9fb5e40b0812fcaed4caf6b20` | `att_f215744df93a47ba93a1335eca242c75`, `att_aa196c597a6f4532bbe94a3df7f7869a` |
| Claude Code | `ses_b1a5239bb00846e8b803b9651d57d3e6` | `att_8a75fb851bfc47a68ea119e2d28e7679`, `att_10ce80f5d8544a48ab0ac4f3ec5d42fd` |

The continuity tokens were `AMPULE_PI_pi-verify-1787729237-72681` and
`AMPULE_CLAUDE_claude-verify-1787729324-73640`; each native resume acknowledgement
contained `users=2`.

The checkpoint phase printed `Ampule portable checkpoints verified`, including
corrupt-cache repair from object storage, lifecycle ordering, credential
absence, and forced startup cache GC:

- Session: `ses_a4cc9f5b6d2d4f6fbbfa3f8317ef97f8`
- Attempts: `att_2d65bebf0da04430903c3c5f23933bd7`,
  `att_661aca2032b64c43a7adb0fb11564dd5`
- Checkpoints: `chk_f9dd83de9a844df98652f87d7a3a1efa`,
  `chk_30bd58a579e24f23b1b24041b11b201d`

After the final reviewed control-plane deployment, `make two-node-lab-setup`
and `make two-node-smoke` passed on 2026-08-26. The proof retired node A,
restored its exact checkpoint on node B without A's workspace/cache, advanced
the checkpoint, and printed `Ampule two-node cross-node restore verified`:

- Session: `ses_8b6eeb5d0d534edebab3e30dffd97dde`
- Nodes: `local-lima`, `local-lima-b`
- Attempts: `att_2100b009d21344feb92ff5bc99947f92`,
  `att_083d1d981008411ea3197a57490d227e`
- Checkpoints: `chk_c44ac7963cfe485e91a121056e5ec5df`,
  `chk_7a8120d6480043efbf600412198d906d`

These are local runtime proofs, not an AWS claim.

### AWS contracts and local integration

`make aws-package-check` passed on 2026-08-26. It ran all Go tests and vet,
guest/mock tests, shell/context checks, local and fail-closed AWS Helm renders,
Terraform format/validation and nine mock-provider tests, AMI package checks,
Linux/amd64 binary cross-builds, ten offline AWS-proof behavior fixtures, and
the critical race suite. Independent cross-reviews found no remaining
actionable issues after the retained-fence and proof-contract fixes.

Packer 1.14.3 with Amazon plugin 1.8.2 also passed full `packer validate`
against synthetic inputs in a credential-free Docker container with networking
disabled. This validates the builder configuration, not a real AMI build or
the supplied AWS identities.

The real local PostgreSQL suite also passed:

```sh
AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres \
  -run 'Postgres$|EnrollmentChallengePostgres$' -count=1 -v
```

Its 17 named tests covered one-use challenge races, concurrent idempotency,
pool authorization, retirement/registration serialization, exact recovery
inventory under overflow, migration, compatible placement, drain fencing,
and checkpoint failure/cold restore. The chart was deployed locally with
`make deploy IMAGE_TAG=aws-package-final`.

These checks prove the tested local contracts. They do not prove real AWS API
behavior or that an AMI can boot and enroll on EC2.

## IMPLEMENTED

The following code exists but its complete AWS acceptance proof has not run:

- Challenge-bound STS enrollment with server-derived account, region, ASG,
  AMI, launch-template, node, and pool admission.
- Exact-target ASG reconciliation: durable write-ahead operations, scale-out
  from zero, retirement/drain, failed-registration replacement, lifecycle
  heartbeats, fail-safe retention, and retained-instance recovery.
- A bounded first fleet contract: 32 desired hosts, up to 64 observed
  instances/lifecycle records, eight concurrent lifecycle mutations, one
  operator replica, and one microVM slot per host.
- AWS Helm profile with external PostgreSQL/S3, private TLS node service,
  immutable image references, Pod Identity service accounts, database CA, and
  server-owned default pool routing.
- Terraform modules for private Multi-AZ RDS, SSE-KMS S3, least-privilege IAM,
  secretless launch templates, and protected non-EKS EC2 fleets.
- Pinned Packer AMI build, checksum/SBOM/provenance generation, separated
  node/relay credentials, KVM preflight, and jailed Firecracker helper.
- A guarded destructive AWS proof and [deployment runbook](aws-production-runbook.md).

AMI package checks, a Packer template, and generated metadata do **not** mean
that an AMI was built. The x86_64 AMI build and real fleet proof remain unrun.

## IN PROGRESS

No implementation work is currently claimed. The reviewed local milestone is
ready for contributor handoff. AWS runtime acceptance is deferred, not running;
no AWS deployment or billable resource creation was attempted.

## PLANNED

- Build and verify the AWS release in an explicitly authorized disposable
  account when one becomes available.
- Codex adapter, real-gateway compatibility, tenant admission/auth, remote
  retention, and richer interactive input.
- Measured checkpoint/restore optimizations, not memory snapshots by default.

See [roadmap.md](roadmap.md) for dependencies and
[contribution-map.md](contribution-map.md) for bounded work items.

## Production blockers

- No real EC2/ASG/EKS proof: nested KVM, workload identity, TLS, lifecycle
  retention, scale-to-zero, and cross-host S3 restore are unverified on AWS.
- No built and release-verified x86_64 execution-host AMI or signed release
  artifact pipeline.
- No tenant authentication, admission limits, or tenant isolation contract.
- No real upstream gateway/provider acceptance run; harness proofs use mocks.
- One active microVM per host and one operator replica. Multi-slot hosts and
  leader election are not implemented.
- Full ext4 checkpoints have no remote retention/garbage collection or
  incremental layers. Recovery uses the latest committed request boundary,
  not exact mid-request process state.
- No PTY/binary transport or mid-request approval protocol. Internal protocol
  upgrades require coordinated drain-and-replace (ADR 0008).

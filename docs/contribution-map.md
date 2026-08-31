# Contribution map

Use this file to claim work and prevent overlapping agent edits.

## Claim protocol

Before broad edits, change one row from `PLANNED` to `IN PROGRESS`. Set the
owner to your name or agent task, branch, and claim date. Commit that claim
before implementation. One owner controls the listed files. Coordinate before
editing another owner's files.

The table status is claim state, not product status. Product implementation
and verification status exists only in [current-state.md](current-state.md).

When work lands, clear the owner, update
[current-state.md](current-state.md), and record the verification evidence.

## Claimable work

| Work item | Status | Owner | Depends on | Primary owned area | Acceptance | Verification |
| --- | --- | --- | --- | --- | --- | --- |
| Authenticated AWS node enrollment | LANDED | — | Verified private node-control foundation | AWS challenge verifier and fleet admission | Challenge-bound instance-role proof; pool derived from expected ASG; replay, stale, and forged callers rejected; real TLS node proof remains an AWS release gate | `.pi/skills/verify-node-security/SKILL.md`; fake AWS failure matrix; ephemeral EC2 enrollment proof |
| AWS execution-pool operator foundation | LANDED | — | Metrics/demand API and authenticated nodes | execution-pool operator, CRD, operator API, exact ASG adapter | Zero-to-one planning; max cap; durable delayed retirement; targeted termination; failed-boot replacement; partial-failure and crash-recovery tests | `.pi/skills/verify-execution-pool-operator/SKILL.md`; fake AWS matrix; real PostgreSQL recovery suite; local Firecracker/security smokes |
| Execution-host AMI package | LANDED | — | AWS operator and enrollment contracts | `deploy/aws/ami`, runtime units, jailer helper | Pinned assets; secretless boot; KVM preflight; jailed process cleanup; checksums/SBOM/provenance contract | `.pi/skills/verify-aws-production-package/SKILL.md`; `make aws-package-check`; actual AMI build remains a release gate |
| AWS infrastructure and lifecycle package | LANDED | — | AWS operator and enrollment contracts | Terraform, AWS Helm, lifecycle reconciliation | Checkpoint-only host IAM; verified-full database TLS; private node TLS; bounded durable lifecycle operations; retention and fenced cleanup | AWS-package and operator skills; Terraform mocks; Helm renders; lifecycle races |
| Adversarial execution-boundary remediation | LANDED | — | Local/AWS package foundation | command delivery, guest/node events, request limits, replay, enrollment, recovery | Replay-safe command ACKs; bounded traffic/runtime/challenges; ordered replay; profile-safe checkpoint adoption; demand-independent lifecycle recovery | `make aws-package-check`; real PostgreSQL suite; `make mvp-smoke`; `make node-security-smoke`; `make two-node-smoke` |
| Final package integration and context | LANDED | — | Package review fixes | README, context docs, final verification | High-leverage findings resolved; local regressions pass; unrun AWS gate explicit | `make aws-package-check`; local smokes; `make context-check` |
| AWS runtime release gate | BLOCKED | Unclaimed; no authorized account available | Built AMI, package, disposable account | AMI build/release pipeline and `scripts/verify-aws-production.sh` | Real jailed KVM, enrollment/TLS/IAM, zero-to-one, drain-to-zero, retained forced termination, distinct-host checkpoint restore; record exact release identities | `.pi/skills/verify-aws-production-package/SKILL.md`; `docs/aws-production-runbook.md` |
| Codex harness adapter | PLANNED | Unclaimed | Stable guest supervisor adapter seam | guest supervisor, guest packaging, harness contract tests | Headless native stream; durable native session state; second microVM resumes full history; no guest credential | New harness skill modeled on Pi and Claude; two-attempt real Firecracker smoke |
| Real gateway compatibility | PLANNED | Unclaimed | Organization supplies test gateway | relay integration fixtures and deployment docs | Claude and Pi streams pass unchanged through a real gateway; credentials stay node-side | `.pi/skills/verify-model-relay/SKILL.md`; secret scan; opt-in integration test |
| Isolated AWS model-credential delivery | PLANNED | Unclaimed | Approved non-gateway credential design | AWS host credential source and relay boundary | Shared host role has no model-secret access; node and guest cannot fetch or read keys; relay remains attempt-bound and does not proxy model semantics | Model-relay and AWS-package skills; IAM negative tests; host-process disclosure tests; disposable AWS proof |
| Tenant authentication/admission design | PLANNED | Unclaimed | Explicit identity-provider choice | public API auth, session ownership, admission ADR | Cross-tenant access rejected before mutation; bounded admission; no model-gateway expansion | Control-plane skill; auth failure matrix; real PostgreSQL isolation tests |
| Remote checkpoint retention | PLANNED | Unclaimed | Approved retention/reference policy | checkpoint metadata, object-store GC | No live restore reference deleted; concurrent commit/GC safe; deletion recoverable and audited | Portable-checkpoint skill; race/failure tests; isolated object-store proof |

## File ownership boundaries

- Control plane: `internal/controlplane`, `internal/store/postgres`, API schema,
  and migrations.
- Execution node: `internal/nodeagent`, Firecracker, host network, and systemd.
- Guest and harnesses: `guest`, guest packaging, VSOCK supervisor, and harness
  adapters.
- Artifact storage: `internal/checkpointartifact` and checkpoint store config.
- Model access: `internal/modelaccess`, `internal/modelrelay`, and relay config.
- Infrastructure: operator, Helm, Terraform modules, and AMI pipeline.
- Project context: `CLAUDE.md`, `docs/*.md`, ADRs, and context verification.

A change can cross boundaries when its acceptance proof requires it. Name one
coordinating owner and list all affected skills in the claim.

## Verification routing

| Area | Read and run |
| --- | --- |
| Control plane, schema, lifecycle | `.pi/skills/verify-control-plane/SKILL.md` |
| Firecracker node, VSOCK, fencing, drain | `.pi/skills/verify-execution-node/SKILL.md` |
| Private node authentication and AWS enrollment | `.pi/skills/verify-node-security/SKILL.md` |
| ExecutionPool planner, operator, retirement, and ASG boundary | `.pi/skills/verify-execution-pool-operator/SKILL.md` |
| AWS Terraform, Helm profile, AMI, jailer, and release proof | `.pi/skills/verify-aws-production-package/SKILL.md` |
| Guest image and pinned harness binaries | `.pi/skills/verify-packaging/SKILL.md` |
| Pi | `.pi/skills/verify-pi-harness/SKILL.md` |
| Claude Code | `.pi/skills/verify-claude-code-harness/SKILL.md` |
| Model relay and secret boundary | `.pi/skills/verify-model-relay/SKILL.md` |
| Checkpoint upload and cold restore | `.pi/skills/verify-portable-checkpoints/SKILL.md` |
| Cross-node restore and drain | `.pi/skills/verify-two-node-restore/SKILL.md` |
| Project context | `.pi/skills/verify-project-context/SKILL.md` |

Run `make check` for every code change. Run `make helm-check` for deployment or
configuration changes. Runtime skills can modify local Kubernetes and Lima;
read their safety boundaries before use.

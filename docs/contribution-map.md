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
| Execution-host AMI | IN PROGRESS | Codex /root, `feat/aws-production-package`, 2026-08-23 | AWS operator and enrollment contracts | Packer, systemd, firewall, pinned assets | `/dev/kvm` probe; no inbound path; checksums and SBOM; exact execution profile | Packaging and execution-node skills; ephemeral EC2 boot test |
| AWS infrastructure module | IN PROGRESS | Codex /root, `feat/aws-production-package`, 2026-08-23 | AWS operator and enrollment contracts | Terraform/OpenTofu and AWS Helm values | Existing EKS/VPC input; ASG, IAM, S3/KMS, RDS, endpoints; least-privilege policy tests | `terraform validate`; policy tests; Helm AWS render; ephemeral AWS proof |
| AWS operator release gate | BLOCKED | Unclaimed | Execution-host AMI and AWS infrastructure module | ASG lifecycle hook, EKS workload identity, private TLS, ephemeral proof | Forced scale-in cannot bypass drain; zero-to-one and drain-to-zero on real EC2; cold restore on a different host | `.pi/skills/verify-execution-pool-operator/SKILL.md`; ephemeral AWS end-to-end proof |
| Codex harness adapter | PLANNED | Unclaimed | Stable guest supervisor adapter seam | guest supervisor, guest packaging, harness contract tests | Headless native stream; durable native session state; second microVM resumes full history; no guest credential | New harness skill modeled on Pi and Claude; two-attempt real Firecracker smoke |
| Real gateway compatibility | PLANNED | Unclaimed | Organization supplies test gateway | relay integration fixtures and deployment docs | Claude and Pi streams pass unchanged through a real gateway; credentials stay node-side | `.pi/skills/verify-model-relay/SKILL.md`; secret scan; opt-in integration test |

## File ownership boundaries

- Control plane: `internal/controlplane`, `internal/store/postgres`, API schema,
  and migrations.
- Execution node: `internal/nodeagent`, Firecracker, host network, and systemd.
- Guest and harnesses: `guest`, guest packaging, VSOCK supervisor, and harness
  adapters.
- Artifact storage: `internal/checkpointartifact` and checkpoint store config.
- Model access: `internal/modelaccess`, `internal/modelrelay`, and relay config.
- Infrastructure: operator, Helm, future AWS module, and future AMI pipeline.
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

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
| Checkpoint-cache GC | PLANNED | Unclaimed | Multi-node checkpoints | `internal/checkpointartifact`, node cache config, new GC tests | High/low watermark, absolute cap, minimum age, active download/upload protection, fail toward retention | `.pi/skills/verify-portable-checkpoints/SKILL.md`; focused race tests; `make checkpoint-smoke` |
| Phase and demand metrics | PLANNED | Unclaimed | Current lifecycle states | store queries, control-plane metrics, operator status | Bounded labels; queue age; lifecycle phase durations; ready/busy/draining counts; pool/profile demand | `.pi/skills/verify-control-plane/SKILL.md`; real PostgreSQL tests; `make check` |
| Internal node protocol v1 | IN PROGRESS | Codex `/root`, `feat/node-protocol-v1`, 2026-08-20 | Current incarnation contract | `pkg/protocol/node/v1`, `internal/controlplane/node.go`, `internal/nodeagent/control.go` | One shared typed wire contract; version negotiation; explicit coordinated-upgrade rule; malformed and version-skew tests | execution-node and control-plane skills; `go test -race ./internal/nodeagent ./internal/controlplane` |
| Authenticated node enrollment | BLOCKED | Unclaimed | Internal node protocol v1 | private node API, identity package, deployment TLS | Verified instance enrollment; short-lived credential bound to pool/node/incarnation; stale and forged callers rejected | New security verification skill; real certificate rotation test; all existing node tests |
| AWS demand adapter | BLOCKED | Unclaimed | Metrics/demand API and authenticated nodes | execution-pool operator, CRD, fake AWS client | Zero-to-one scaling; max cap; delayed drain; targeted termination; partial-failure tests | Operator fake-client suite; Helm render; existing control-plane tests |
| Execution-host AMI | BLOCKED | Unclaimed | AWS demand adapter contract | Packer, systemd, firewall, pinned assets | `/dev/kvm` probe; no inbound path; checksums and SBOM; exact execution profile | Packaging and execution-node skills; ephemeral EC2 boot test |
| AWS infrastructure module | BLOCKED | Unclaimed | Auth and operator IAM contract | Terraform/OpenTofu and AWS Helm values | Existing EKS/VPC input; ASG, IAM, S3/KMS, RDS, endpoints; least-privilege policy tests | `terraform validate`; policy tests; Helm AWS render; ephemeral AWS proof |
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

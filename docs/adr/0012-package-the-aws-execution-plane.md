# ADR 0012: Package the AWS execution plane

- Status: Accepted
- Date: 2026-08-26

## Context

Ampule needs a reproducible self-hosted installation, not only a Firecracker
API on a hand-configured machine. The deployment must preserve the simple
session resource, external execution hosts, and credential-injecting relay.
Packaging must not imply that an unrun cloud installation is verified.

## Decision

Use existing EKS for the control plane and a separate EC2 Auto Scaling Group
for execution hosts. Hosts never join Kubernetes. Terraform owns durable AWS
infrastructure; Helm owns control-plane workloads; the operator owns bounded
capacity/lifecycle reconciliation against an exact server-approved fleet.

Terraform provisions private Multi-AZ PostgreSQL, versioned SSE-KMS S3,
Pod Identity roles, pinned launch templates, and protected scale-to-zero
fleets. The organization supplies EKS/VPC connectivity, private DNS/TLS,
secret materialization, and its model gateway/provider routes. New sessions
use a server-selected pool, not a caller-supplied fleet identity.

Packer builds a generic x86_64 AMI from pinned binaries and guest assets.
User data carries coordinates and secret references, never credential values.
Node and relay services have separate credential access. A narrow privileged
helper launches jailed Firecracker processes, verifies cgroup death before
cleanup, and fails startup closed on unresolved orphans. No tenant filesystem
is mounted on the host.

Release evidence has separate layers: local contracts, Packer validation,
actual AMI build, and real AWS end-to-end proof. None substitutes for the next.
The destructive proof requires explicit identities and a disposable account;
it must exercise retained forced termination as well as ordinary cold restore.

## Consequences

- Existing organizations keep infrastructure, credentials, and model policy.
- The first package deliberately supports one microVM slot per host and one
  operator replica. Multi-slot isolation and leader election require new proof.
- Full-workspace request-boundary checkpoints remain the recovery contract.
- No account is available for the current AWS proof. The package is implemented,
  not production-verified; the current evidence lives in
  `docs/current-state.md`.

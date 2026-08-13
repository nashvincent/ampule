# ADR 0002: Kubernetes manages slow infrastructure

- Status: Accepted
- Date: 2026-08-10

## Decision

Kubernetes hosts the control-plane software and reconciles slow infrastructure resources such as `ExecutionPool`. It does not hold one resource per session, request, attempt, checkpoint, or interactive event.

Execution nodes run outside Kubernetes and connect outward to the control plane. In production these nodes are dedicated EC2 instances; locally the first node is the `firecracker-lab` Lima VM.

## Consequences

- Session/request/lease truth belongs in PostgreSQL.
- Workspace, harness state, and native JSONL belong in object storage plus node-local caches.
- Interactive input and output do not pass through the Kubernetes API server.
- Execution hosts can be drained, replaced, and scaled independently of the EKS control-plane cluster.

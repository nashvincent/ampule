# Roadmap

This roadmap records dependency order. It does not claim implementation
status. See [current-state.md](current-state.md) for status evidence.

## Foundation dependency

The roadmap starts after the verified foundation recorded in
[current-state.md](current-state.md), including the exact internal node protocol
v1, database-backed capacity signals, bounded metrics, and checkpoint-cache
GC. That foundation is a dependency for every milestone below.

## Next: operational foundation

### 8. Authenticated node control plane

Dependencies: verified foundation.

- Separate the private node listener from the public session API.
- Issue a short-lived, single-use enrollment challenge.
- Verify a challenge-bound SigV4 STS proof from the EC2 instance identity role.
- Derive node, account, region, Auto Scaling Group, AMI, and pool admission
  from server-side AWS state; never trust the requested pool by itself.
- Issue and rotate a credential bound to node, pool, and incarnation.
- Require TLS plus the bound short-lived credential on every node call.

This is a production security gate.

### 9. AWS execution-pool operator

Dependencies: milestones 7 and 8.

- Extend `ExecutionPool` for one externally provisioned EC2 Auto Scaling Group.
- Scale from durable queued demand, including zero to one.
- Match architecture and execution profile before placement.
- Persist an exact node, incarnation, and instance operation before drain and
  targeted termination.
- Replace failed-to-register instances without reducing desired capacity.
- Authenticate the operator and compare CR identity with the server-owned
  fleet catalog before AWS access.
- Use lifecycle hooks as a forced scale-in fallback.
- Publish desired, registered, ready, busy, draining, and queued status.
- Add leader election before allowing more than one operator replica.

The operator must not provision VPCs, IAM, or AMIs. Infrastructure as code owns
those resources.

### 10. AWS production package

Dependencies: milestone 9.

- Build a pinned execution-host AMI with Firecracker, the node agent, relay,
  guest assets, firewall, systemd units, checksums, and an SBOM.
- Add Terraform or OpenTofu for ASG, launch template, IAM, S3/KMS, RDS, network
  policy, and EKS integration.
- Add a production Helm profile with external PostgreSQL and S3, private node
  service, TLS, workload identity, image digests, and availability policy.
- Run an ephemeral AWS proof: scale from zero, checkpoint, drain to zero, start
  a different EC2 node, and restore.

## Product expansion after the AWS proof

- Codex harness adapter.
- Real-gateway compatibility suites for supported native protocols.
- Request-time approvals, PTY input, and binary WebSocket transport.
- Tenant identity, admission limits, retention, quotas, and audit integration.
- Session fork from a committed checkpoint with fresh identities and relay
  bindings.

## Optimize only after measurement

- Sparse-extent zstd workspace encoding.
- Parallel guest preparation and workspace restore.
- Cache-aware placement.
- Sealed changed-block layers and incremental checkpoints.
- Warm infrastructure pools.
- RAM or CPU snapshots for mid-request resume.

Do not implement RAM snapshots or a generic VM API to avoid measured work in
the ordered milestones.

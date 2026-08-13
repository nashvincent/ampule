# Roadmap

This roadmap records dependency order. It does not claim implementation
status. See [current-state.md](current-state.md) for status evidence.

## Foundation dependency

The roadmap starts after the verified foundation recorded in
[current-state.md](current-state.md). That foundation is a dependency for every
milestone below.

## Next: operational foundation

### 6. Internal node protocol

Dependencies: verified foundation.

- Replace the stale `pkg/protocol/node/v1` package with the actual typed wire
  contract.
- Add explicit protocol negotiation and a coordinated pre-release upgrade
  rule.
- Test malformed messages, stale incarnations, and version skew.

### 7. Capacity and observability

Dependencies: milestone 6.

- Publish bounded metrics for queue age, lifecycle phases, eligible nodes,
  checkpoint upload and restore, and cache outcomes.
- Add a product-internal demand summary by execution pool and profile.
- Add checkpoint-cache garbage collection with high and low watermarks, an
  absolute cap, minimum age, and active-artifact protection.
- Keep session and request IDs out of metric labels.

### 8. Authenticated node control plane

Dependencies: milestone 6.

- Separate the private node listener from the public session API.
- Enroll a node from verified cloud instance identity.
- Issue and rotate a credential bound to node, pool, and incarnation.
- Require mTLS or equivalent authenticated transport on every node call.

This is a production security gate.

### 9. AWS execution-pool operator

Dependencies: milestones 7 and 8.

- Extend `ExecutionPool` for one externally provisioned EC2 Auto Scaling Group.
- Scale from durable queued demand, including zero to one.
- Match architecture and execution profile before placement.
- Drain an idle or completed node before targeted termination.
- Use lifecycle hooks as a forced scale-in fallback.
- Publish desired, registered, ready, busy, draining, and queued status.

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

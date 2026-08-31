# Roadmap

This file records dependency order, not proof of implementation. See
[current-state.md](current-state.md) for evidence and release blockers.

## Foundation

The dependency chain is:

1. Durable session/request lifecycle and raw-process microVM execution.
2. Native Pi and Claude Code adapters.
3. Simple credential-injecting node relay.
4. Portable content-addressed workspace checkpoints.
5. Exact execution profiles, incarnation fencing, and cross-node restore.
6. Database-backed capacity signals, metrics, and bounded local caches.
7. Authenticated private node control.
8. Exact-target AWS pool reconciliation and termination retention.
9. AWS AMI, Terraform, Helm, and guarded release-proof package.
10. Replay-safe commands, bounded traffic/runtime, compatible recovery, and
    fail-closed AWS TLS/IAM hardening.

The current implementation and verification boundary for each layer is in
[current state](current-state.md). Do not rebuild these layers from this list.

## Next release gate: real AWS acceptance

Depends on the packaged foundation and an explicitly authorized disposable AWS
account. This gate is deferred while no account is available.

1. Build pinned x86_64 release assets and the execution-host AMI; publish signed
   checksums, SBOM, and provenance.
2. Provision the existing-EKS composition at zero execution capacity.
3. Establish private TLS/DNS, Pod Identity, and verified-full database
   credentials. Use an organization gateway with `authentication.type: none`
   until isolated model-credential delivery exists.
4. Run the guarded proof: zero-to-one, jailed microVM execution, S3/KMS
   checkpoint, drain-to-zero, different-host cold restore, forced termination
   heartbeat/retention, safe retained cleanup, and replacement restore.
5. Record exact release identities and evidence; only then change AWS support
   from implemented to runtime-verified.

Follow [the runbook](aws-production-runbook.md). Do not bypass this gate with
mock-provider results or attempt to find ambient AWS credentials.

## Independent work while AWS is deferred

These are separate bounded workstreams; choose a contribution-map item.

1. Real-gateway compatibility for existing Claude/Pi protocols. Depends on an
   organization-provided test endpoint and authorized credentials.
2. Isolated AWS model-credential delivery. It must not grant the shared host
   role model-secret authority, expose keys to the node or guest, or proxy
   model traffic.
3. Codex harness adapter. Depends on the versioned supervisor seam, durable
   native state, and a two-attempt Firecracker proof.
4. Tenant authentication and admission contract. Depends on a chosen identity
   integration; keep model policy and broad usage accounting in the gateway.
5. Remote checkpoint retention and garbage collection. Depends on a durable
   reference policy that cannot delete a live restore point.
6. Request-time approvals, PTY input, and binary transport. Depends on explicit
   harness requirements, not a normalized event abstraction.

## Optimize only after measurement

- Sparse-extent encoding and sealed changed-block checkpoint layers.
- Parallel guest preparation/restore and cache-aware placement.
- Multiple isolated slots per host and operator leader election.
- Warm infrastructure plumbing and artifact distribution.
- Session fork with fresh identity/relay bindings.
- RAM/CPU snapshots only for a measured mid-request continuation use case.

Keep `AgentSession` as the public resource. Do not add an Ampule model gateway,
generic VM API, or per-session CRD as an optimization shortcut.

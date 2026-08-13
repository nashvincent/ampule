---
name: verify-two-node-restore
description: Verify Ampule places consecutive attempts on independent Lima execution nodes and cold-restores the exact committed checkpoint through shared object storage.
---

# Verify Ampule two-node restore

Use this skill for multi-node placement, node incarnation fencing, drain,
execution-profile compatibility, shared checkpoint storage, or cross-node
restore changes.

## Boundary

Node A is `firecracker-lab` / `local-lima` with state in
`/var/lib/ampule`. Node B is `firecracker-lab-b` / `local-lima-b` with state
in `/var/lib/ampule-b`. The two agents must never share a node identity or a
local checkpoint cache.

## Verification

1. Run `make check`.
2. Run `make two-node-lab-setup`. It must leave node B stopped and disabled,
   and restore node A to its normal enabled state.
3. Run `make two-node-smoke` with the API, PostgreSQL, and checkpoint object
   store available through the normal local gateways.
4. If the verifier fails, inspect both node journals and PostgreSQL before
   retrying. Do not copy node A's `/var/lib/ampule` data into node B's
   `/var/lib/ampule-b` directory.

## Pass criteria

- Request one runs on `local-lima` and commits checkpoint one.
- Before node B starts its agent, its dedicated data directory has neither the
  session workspace nor checkpoint one's exact content-addressed manifest and
  blob.
- Node A is explicitly drained using its current incarnation before its agent
  stops.
- Request two runs on `local-lima-b`, records checkpoint one as its exact
  restore source, and reads the unique marker written on node A.
- Both attempts, the durable session, and both nodes use the same pinned
  execution-profile revision.
- Request two commits a later checkpoint and neither host retains a
  Firecracker process.
- Cleanup stops and disables node B and returns node A to `ready`, including
  after a verifier failure.
- The verifier prints `Ampule two-node cross-node restore verified`.

## Diagnose

```sh
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab-b -- journalctl -u ampule-node-agent.service --no-pager -n 200
kubectl --context rancher-desktop -n ampule-system exec postgres-0 -- psql -U ampule -d ampule -c 'select id, incarnation_id, state, active_attempt_id, execution_profile->>''revision'' from execution_nodes order by id'
```

Do not claim cross-node durability from two node registrations or native output
alone. The trusted database restore identity and node B's cold-cache assertion
are required.

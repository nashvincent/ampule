---
name: verify-execution-node
description: Verify Ampule's Lima node agent, Firecracker lifecycle, VSOCK guest supervisor, input/cancel, and durable workspace behavior.
---

# Verify Ampule execution node

Use this skill for `cmd/node-agent`, `internal/nodeagent`, `pkg/protocol`,
`guest`, `deploy/lima`, or guest-image build changes.

## Boundary

Execution nodes stay outside Kubernetes and poll outward (`README.md`). A
request uses a fresh Firecracker attempt while `/workspace` survives across
attempts. Each process registers one immutable execution profile and one random
process incarnation. A unit test or mocked process cannot prove this boundary.

The node ID is stable placement identity; the incarnation is a fencing epoch,
not a credential. Every internal node call must carry it, and an old process
must lose authority when a replacement incarnation owns that node ID. The
session, attempt, and new checkpoint manifest must retain the exact registered
profile. Do not weaken exact matching to a display version or architecture
check alone.

## Verification

1. Run `make check` for Go, guest-supervisor, and shell tests (`Makefile`).
2. For guest changes, run `make guest-build`. The build must
   checksum the immutable Ubuntu base and produce the versioned ext4 image.
3. For harness or guest-network changes, run `make model-relay-lab-setup`
   twice. The shared relay setup must be idempotent.
4. Run `make node-deploy`, then `make node-status`. The
   systemd service must be active and registered without repeated poll errors.
5. Run the harness-specific `make raw-smoke`, `make pi-smoke`, or
   `make claude-code-smoke` target. Run `make mvp-smoke` for shared
   Firecracker, VSOCK, workspace, networking, or cleanup changes.
6. For checkpoint configuration, caching, restore, or Request-boundary teardown
   changes, run `make checkpoint-smoke`; a same-node mutable-disk continuation
   is not sufficient.
7. For execution-profile, process-incarnation, placement, or drain changes,
   run the PostgreSQL multi-node integration test and perform the two-host
   acceptance proof below.

## Pass criteria

- The verifier prints `Ampule local MVP verified` and two different attempt IDs.
- The second attempt reads the unique first-attempt marker.
- Pi's second attempt uses a different microVM and only receives
  `PI_RESUME_ACK` when its durable native session includes the first user and
  assistant records.
- Claude Code's second attempt uses a different microVM and only receives
  `CLAUDE_RESUME_ACK` when its durable native session includes the first user
  and assistant records.
- A real guest reaches relay port `18083` but is rejected from Lima SSH and
  retired direct model ports `18081`/`18082`; forwarding remains disabled.
- Cancellation reaches `cancelled`, not generic `failed`.
- The guest emits `run.exited` only after `sync()`; no changed-file scan or
  changed-file platform API is introduced.
- Firecracker is torn down before the closed workspace is checkpointed. The
  public Request becomes terminal only after checkpoint commit, and the next
  attempt restores the exact committed manifest.
- The first placement pins one valid profile from registered node to session,
  attempt, `attempt.start`, and version-2 checkpoint manifest. An incompatible
  node is never selected and rejects an incompatible start before side effects.
- The profile includes the actual guest-kernel and guest-image digests.
- Every internal call is fenced to the current node incarnation. A process
  with an active attempt cannot be replaced. An idle process may be replaced,
  but the stale process must exit without registering again. A stale
  incarnation cannot claim, ack, append events, or commit checkpoints.
- `ready` nodes may be placed; `busy` nodes own an attempt; `draining` nodes
  receive no new work but may finish their fenced attempt; only an empty
  draining node becomes `offline`. Stale reconciliation covers busy and
  draining attempts.
- `SIGTERM` is a hard-loss path. A graceful maintenance flow must drain, wait
  for the checkpoint boundary, mark the empty node offline, and then stop it.
- `pgrep -x firecracker` is empty after terminal cleanup.

## Two-host acceptance

Multi-node behavior requires two independent execution hosts, not two process
names sharing one mutable data directory:

1. Register nodes A and B with the same sealed execution profile and distinct
   node and incarnation IDs.
2. Run Request 1 on A and commit a unique workspace marker.
3. Drain A and make it unavailable. Confirm it is not selected again.
4. Ensure B has neither A's mutable session disk nor its checkpoint-cache
   object, then submit Request 2.
5. Prove B downloads Request 1's exact committed checkpoint from shared object
   storage, reads the marker, and commits a newer checkpoint.
6. Query PostgreSQL for distinct node, incarnation, and attempt IDs; the exact
   `restored_checkpoint_id`; one profile revision across node/session/attempt/
   manifest; and the expected drain/offline state.
7. Prove both hosts have no Firecracker process after cleanup.

Version-1 manifests may be exercised only as a migration fixture. Nodes must
emit version 2, and all version-2 restores require exact profile equality.

## Diagnose

```sh
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-model-relay.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-pi-mock.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-claude-mock.service --no-pager -n 200
limactl shell firecracker-lab -- find /var/lib/ampule/attempts -name console.log -print
limactl shell firecracker-lab -- pgrep -a firecracker
```

Do not claim workspace or harness-session durability from native output alone;
a two-attempt restore assertion is required. Do not claim cross-node
portability from two attempts on the same host.

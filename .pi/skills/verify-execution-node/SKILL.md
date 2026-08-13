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
attempts. A unit test or mocked process cannot prove this
boundary.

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
- `pgrep -x firecracker` is empty after terminal cleanup.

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
a two-attempt restore assertion is required.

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
3. For Pi or guest-network changes, run `make pi-lab-setup`, then run it a
   second time to prove installation is idempotent.
4. Run `make node-deploy`, then `make node-status`. The
   systemd service must be active and registered without repeated poll errors.
5. Run `make raw-smoke` for raw-process-only changes or `make pi-smoke` for
   Pi-only changes. Run `make mvp-smoke` for shared Firecracker, VSOCK,
   workspace, networking, or cleanup changes.

## Pass criteria

- The verifier prints `Ampule local MVP verified` and two different attempt IDs.
- The second attempt reads the unique first-attempt marker.
- Pi's second attempt uses a different microVM and only receives
  `PI_RESUME_ACK` when its durable native session includes the first user and
  assistant records.
- Cancellation reaches `cancelled`, not generic `failed`.
- The guest emits `run.exited` only after `sync()`; no changed-file scan or
  changed-file platform API is introduced.
- `pgrep -x firecracker` is empty after terminal cleanup.

## Diagnose

```sh
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-pi-mock.service --no-pager -n 200
limactl shell firecracker-lab -- find /var/lib/ampule/attempts -name console.log -print
limactl shell firecracker-lab -- pgrep -a firecracker
```

Do not claim workspace or Pi-session durability from native output alone; a
two-attempt restore assertion is required.

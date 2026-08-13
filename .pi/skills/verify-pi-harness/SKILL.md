---
name: verify-pi-harness
description: Verify Pi guest packaging, relayed model access, native JSON replay, and durable continuation across replacement microVMs.
---

# Verify Ampule's Pi harness

## When this applies

Use this skill for Pi adapter changes under `internal/controlplane`,
`internal/nodeagent`, `guest`, `deploy/lima`, `scripts/verify-pi-harness.sh`, or
the Pi portions of the OpenAPI contract.

## Boundary

The proof is not “Pi printed text.” Request one and request two must run in
different Firecracker microVMs. The second response is accepted only when Pi's
session under `/workspace/.ampule/pi` contains both the prior user input and the
prior assistant acknowledgement. The guest may reach only its attempt-bound
model-relay route and has no general external egress.

## Validation loop

1. Run `make check`.
2. For guest packaging or supervisor changes, run `make guest-build`.
3. Run `make model-relay-lab-setup` twice; installation must be idempotent.
4. Run `make node-deploy`, then `make model-relay-lab-status` and `make node-status`.
5. Run `make pi-smoke`.
6. For shared Firecracker, VSOCK, workspace, or cleanup changes, also run
   `make raw-smoke`.

## Runtime exercise

`make pi-smoke` resets and reloads the Ampule-owned mock-llm scenario, proves a
forged resume without assistant history is rejected, creates a durable Pi
session, and submits two Requests. It must print `Ampule Pi harness verified`
with two distinct attempt IDs and the continuity token.

## Pass criteria

- Pi 0.84.1 and its pinned Node runtime are present in the immutable guest.
- `mock-llm` 0.1.29 serves only on loopback `127.0.0.1:19081`.
- The guest-to-host firewall allows only relay port `18083` and rejects Lima
  SSH plus retired direct ports `18081` and `18082` from a real guest.
- Pi receives only the relay URL and a public placeholder credential; relay
  unit tests prove node-owned upstream authorization injection.
- The negative resume probe is rejected before the real microVM run.
- Both Requests complete and use different attempt IDs.
- Native Pi JSON is retained and replayed through `event: harness` unchanged.
- The second stream contains `PI_RESUME_ACK:<token>:users=2`.
- No Firecracker process remains after terminal cleanup.

## Logs to inspect on failure

```sh
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-model-relay.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-pi-mock.service --no-pager -n 200
limactl shell firecracker-lab -- find /var/lib/ampule/attempts -name console.log -print
```

Control-plane logs:

```sh
kubectl --context rancher-desktop -n ampule-system logs deployment/session-api --tail=200
```

## Failure loop

Identify whether the failure is model matching, guest boot/VSOCK, Pi execution,
native-event persistence, or workspace continuation. Fix the failing layer and
rerun from `make check`; do not weaken the history predicate or replace the
second-attempt assertion with a canned success.

## Real blockers

- `/dev/kvm` is unavailable inside `firecracker-lab`.
- The pinned Node or npm artifacts are not already cached and the execution
  host has no temporary download access.
- Rancher Desktop is not running with the guarded `rancher-desktop` context.

## Final report

Include the commands run, the two attempt IDs, the continuity acknowledgement,
and whether the raw-process regression suite also ran. Never report “should
work”; quote the observed verifier output.

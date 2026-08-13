---
name: verify-model-relay
description: Verify Ampule model-route binding, transparent protocol streaming, node-owned authentication, credential non-leakage, and relay-only guest networking.
---

# Verify Ampule's model relay

## When this applies

Use this skill for changes under `internal/modelaccess`, `internal/modelrelay`,
`internal/nodeagent/modelrelay.go`, model-binding control-plane code,
`cmd/model-relay`, relay-related `deploy/lima` files, or
`scripts/verify-model-relay.sh`.

## Security boundary

The control plane persists only a non-secret route binding. The node agent
binds an exact attempt and guest source IP to that route over a Unix socket.
Only the relay reads the systemd credential. The real credential must never
enter VSOCK, `/workspace`, native JSONL, the node-agent environment, or service
logs. A harness-provided credential is untrusted and must be stripped before
the relay injects node-owned authority.

## Validation loop

1. Run `make check` (`Makefile`). It covers route-catalog validation, exact
   route revision matching, source/attempt ownership, auth stripping and
   injection, fixed native endpoint and model authorization, per-attempt
   circuit breakers, byte-preserving request forwarding, early stream
   flushing, redirect pass-through, and no application retries.
2. Run `make helm-check` to lint and render the local chart with an explicit
   Kubernetes context.

3. For deployment or service changes, run `make model-relay-lab-setup` twice.
   Both runs must preserve the root-owned development credentials and leave
   the relay and loopback-only mocks active.
4. Run `make node-deploy`, then `make model-relay-lab-status` and
   `make node-status`.
5. Run `make model-relay-smoke`. This is a real Firecracker exercise, not an
   HTTP-only relay test.

## Runtime proof

`make model-relay-smoke` runs the raw-process, Pi, and Claude Code verifiers.
`make mvp-smoke` additionally runs the portable-checkpoint verifier. It must
observe:

- a real guest can connect to relay port `18083` but not host ports `22`,
  `18081`, or `18082`, and IPv6 is disabled on both guest and TAP so link-local
  traffic cannot bypass that IPv4 policy;
- Pi and Claude each continue across two different microVM attempts;
- Claude's strict upstream accepts the request only after the relay replaces
  the guest placeholder with the exact node-owned `x-api-key`;
- neither upstream credential occurs in execution-node data, route/harness
  configuration, persisted native-event replay, node/relay logs, or the
  node-agent environment; and
- when `make mvp-smoke` runs, neither checkpoint-store credential occurs in
  PostgreSQL execution data, native replay, node-agent environment/data, or
  node-agent logs;
- no Firecracker process remains.

Pi authentication injection and protocol transparency are additionally
covered by the model-relay unit tests. Do not weaken the runtime test merely
because the local Pi mock cannot safely read the relay's credential file.

## Logs to inspect on failure

```sh
limactl shell firecracker-lab -- journalctl -u ampule-model-relay.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-pi-mock.service -u ampule-claude-mock.service --no-pager -n 200
limactl shell firecracker-lab -- sudo iptables -S AMPULE_TAP_INPUT
limactl shell firecracker-lab -- pgrep -a firecracker
```

Never print or copy `/etc/ampule/credentials/*` while diagnosing. Compare
credentials only inside the trusted host with quiet predicates.

## Failure loop

Classify failures as route resolution, binding ownership, relay forwarding,
upstream authentication, guest firewall, native persistence, or cleanup. Fix
the failing layer, rerun `make check`, then repeat the real smoke. Do not solve
an auth failure by moving a credential into the guest.

## Done checklist

- [ ] Static checks and focused relay tests pass.
- [ ] Helm lint/render pass with the same route catalog as Lima.
- [ ] Relay setup is idempotent and services are active.
- [ ] Raw, Pi, and Claude real-microVM proofs pass.
- [ ] Credential-absence checks pass without exposing credential values.
- [ ] No Firecracker process remains.

## Final report

Quote the commands, the three reported session IDs, and the final
`Ampule model relay verified` line. Never include any credential value and
never report “should work.”

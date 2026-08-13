---
name: verify-claude-code-harness
description: Verify Claude Code guest packaging, relayed Anthropic Messages access, native stream-JSON replay, and durable continuation across replacement microVMs.
---

# Verify Ampule's Claude Code harness

## When this applies

Use this skill for Claude Code adapter changes under `internal/controlplane`,
`internal/nodeagent`, `guest`, `deploy/lima`,
`scripts/verify-claude-code-harness.sh`, or the Claude Code portions of the
OpenAPI contract.

## Boundary

The proof is not “Claude printed text.” Request one and request two must run in
different Firecracker microVMs. Claude Code's native session state must survive
under `/workspace/.ampule/claude`, and the second model request is accepted only
when it contains the first user message and exact assistant acknowledgement.
The guest may reach only its attempt-bound model-relay route and has no general
external egress. The upstream credential remains on the execution host.

## Validation loop

1. Run `make check`.
2. For guest packaging or supervisor changes, run `make guest-build` twice. The
   second run must reuse the immutable versioned image rather than overwrite it.
3. Run `make model-relay-lab-setup` twice; installation must be idempotent.
4. Run `make node-deploy`, then `make model-relay-lab-status` and
   `make node-status`.
5. Run `make claude-code-smoke`.
6. For shared Firecracker, VSOCK, workspace, event, or cleanup changes, also
   run `make raw-smoke` and `make pi-smoke`.

## Runtime exercise

`make claude-code-smoke` first proves the Ampule-owned Anthropic mock rejects a
forged resume without assistant history. It then creates one durable Claude
Code session and submits two Requests. It must print
`Ampule Claude Code harness verified` with two distinct attempt IDs and the
continuity token.

## Pass criteria

- Official Claude Code 2.1.227 for Linux ARM64 is checksum-verified and present
  in the immutable guest.
- Claude runs headlessly with `claude -p`, native stream-JSON output, and no
  TUI/PTY emulation or platform event normalization.
- Claude runs unprivileged; unattended tool approval relies on the Firecracker
  and host-only-network boundary.
- The Anthropic mock listens only on loopback `127.0.0.1:19082`.
- The guest-to-host firewall allows only relay port `18083` and rejects Lima
  SSH plus the retired direct ports `18081` and `18082` from a real guest.
- The strict mock accepts only the exact node-owned `x-api-key`; the guest
  receives a public placeholder rather than the upstream credential.
- The negative resume probe is rejected before the real microVM run.
- Both Requests complete and use different attempt IDs.
- The second stream contains
  `CLAUDE_RESUME_ACK:<token>:users=2`.
- No Firecracker process remains after terminal cleanup.

## Logs to inspect on failure

```sh
limactl shell firecracker-lab -- journalctl -u ampule-node-agent.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-model-relay.service --no-pager -n 200
limactl shell firecracker-lab -- journalctl -u ampule-claude-mock.service --no-pager -n 200
limactl shell firecracker-lab -- find /var/lib/ampule/attempts -name console.log -print
kubectl --context rancher-desktop -n ampule-system logs deployment/session-api --tail=200
```

## Failure loop

Identify whether the failure is Anthropic protocol matching, guest boot/VSOCK,
Claude execution, native-event persistence, or workspace continuation. Fix the
failing layer and rerun from `make check`; do not weaken the history predicate
or replace the second-attempt assertion with a canned success.

## Final report

Include the commands run, the two attempt IDs, the exact resume
acknowledgement, and whether raw-process and Pi regressions also ran. Never
report “should work”; quote the observed verifier output.

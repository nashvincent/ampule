---
name: verify-control-plane
description: Verify Ampule session API, PostgreSQL lifecycle, scheduler, native SSE replay, and public contract changes.
---

# Verify Ampule control plane

Use this skill for changes under `cmd/session-api`, `internal/controlplane`,
`internal/store`, `internal/domain`, `db/migrations`, or `api/openapi`.

## Contract

The control plane owns session/request/attempt truth in PostgreSQL, not CRDs
(`README.md`, `AGENTS.md`). It preserves native harness records instead of
normalizing them.

## Verification

1. Run `make check` (`Makefile`). This must pass formatting, all Go tests, the
   OpenAPI contract test, guest tests, shell syntax, and `go vet`.
2. For handler-only changes, inspect or add focused tests in
   `internal/controlplane` before relying on runtime smoke.
3. For migration, scheduling, state-transition, SSE, input, cancellation, or
   pause/resume changes, deploy locally with `make deploy IMAGE_TAG=verify` and
   run `make smoke`.
4. Run `make raw-smoke` for raw-process lifecycle changes, `make pi-smoke`
   for Pi changes, and `make claude-code-smoke` for Claude Code validation,
   scheduling, or native-event channel changes.
5. Run `make mvp-smoke` for shared request/attempt/workspace behavior. It runs
   both real-Firecracker suites sequentially.

## Pass criteria

- Every command exits zero.
- `/healthz` identifies Ampule and `/readyz` confirms PostgreSQL readiness.
- Requests reach their intended terminal states; no accepted request is left
  behind because a node heartbeat or lease was rolled back.
- Pi and Claude Code output is replayed as native `event: harness` payloads while Ampule-owned
  attempt state remains on `event: lifecycle`.
- The OpenAPI file describes the implemented MVP, not aspirational endpoints.

## Diagnose

Use only the local context:

```sh
kubectl --context rancher-desktop -n ampule-system logs deployment/session-api --tail=200
kubectl --context rancher-desktop -n ampule-system exec postgres-0 -- \
  psql -U ampule -d ampule -c 'select id,state,attempt_id from requests order by created_at desc limit 10;'
```

Never weaken `scripts/require-local-context.sh` to make a check pass.

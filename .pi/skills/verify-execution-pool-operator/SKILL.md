---
name: verify-execution-pool-operator
description: Verify Ampule execution-pool planning, operator reconciliation, node retirement, AWS Auto Scaling boundaries, and ExecutionPool CRD or Helm changes.
---

# Verify the execution-pool operator

Use this skill for `cmd/execution-pool-operator`, `internal/executionpool`,
`internal/awsasg`, operator-only capacity APIs, node-retirement schema, or
`ExecutionPool` CRD and Helm changes.

## Safety boundary

- PostgreSQL demand and node state are authoritative; a CRD is not session
  truth.
- Persist the exact operation before any node or AWS mutation.
- Scale-in retires and offlines an exact node incarnation before terminating
  its exact ASG instance. Generic desired-capacity decreases are forbidden.
- Re-describe and validate the server-owned ASG, ownership tag, immutable
  launch template, instance membership, and scale-in protection before every
  AWS mutation.
- Keep one operator replica until leader election exists.
- Use an explicit Kubernetes context. Never point local verification at AWS.

## Verification

Run:

```sh
go test -race ./cmd/execution-pool-operator ./internal/executionpool \
  ./internal/awsasg ./internal/operatorauth ./internal/controlplane \
  ./internal/store/postgres -count=1
make check
make helm-check
```

For inventory, retirement, or migration changes, port-forward the local
PostgreSQL service and run every named PostgreSQL integration test:

```sh
kubectl --context rancher-desktop -n ampule-system \
  port-forward svc/postgres 25432:5432
AMPULE_TEST_DATABASE_URL='postgres://ampule:ampule-local-only@127.0.0.1:25432/ampule?sslmode=disable' \
  go test ./internal/store/postgres -run 'Postgres$' -count=1 -v
```

For CRD, Helm, control-plane, or controller changes, deploy only after
`scripts/require-local-context.sh rancher-desktop kubectl` succeeds, then run:

```sh
make deploy IMAGE_TAG=operator-verify
make smoke
make capacity-smoke
make node-security-smoke
```

`make deploy` must apply the CRD explicitly before Helm. Helm does not upgrade
files under `crds/` for an existing release.

## Pass criteria

- Planner and controller tests cover status-before-action, crash/retry phases,
  spec-change holds, demand recovery, registration grace, and exact-target
  termination.
- More than 500 unrelated historical tombstones cannot crowd out batched exact
  offline recovery targets. Truncated generic inventory cannot authorize
  ordinary scaling or prevent independently verified lifecycle recovery.
- The first AWS envelope rejects more than 32 desired hosts or 64 observed
  instances/lifecycle records. Concurrent heartbeats retain exact per-target
  validation and durable write-ahead status.
- Deadline expiry never substitutes for successful fencing. Retained cleanup
  re-establishes the idempotent fence after failed or lost acknowledgements.
- An already-offline target stays offline when its retirement tombstone is
  added.
- Missing, stale, truncated, mismatched, or unverifiable evidence holds
  capacity without an external mutation.
- The local static pool remains ready and existing Firecracker/security smokes
  pass.

Real AWS remains a separate release gate. Before claiming production support,
prove Pod Identity/IAM, private TLS, lifecycle-hook fallback, scale zero to one,
safe drain to zero, and cold restore on a different ephemeral EC2 host.

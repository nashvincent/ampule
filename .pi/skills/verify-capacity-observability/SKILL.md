---
name: verify-capacity-observability
description: Verify Ampule's pool/profile demand summary, bounded Prometheus metrics, lifecycle durations, and scheduler signals.
---

# Verify capacity and observability

Use this skill for `internal/capacity`, `internal/telemetry`, capacity queries,
`/internal/v1/capacity/demand`, `/metrics`, or scheduler metric changes.

## Invariants

- PostgreSQL product state, not Kubernetes objects or process-local queues, is
  the source of autoscaling demand.
- Only accepted Requests without an Attempt are queued demand. Provisioning
  Attempts must not be counted twice.
- Groups use execution pool and immutable profile revision. `unassigned` is
  reserved for a Session waiting for its pool's first compatible node.
- Metric labels never include Session, Request, Attempt, checkpoint, or node
  identities.
- Ready slots are eligible; busy, draining, and offline slots are not.

## Verification

1. Run `make check` and
   `go test -race ./internal/telemetry ./internal/controlplane ./internal/store/postgres`.
2. Run the real PostgreSQL test:

   ```sh
   AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres \
     -run 'CapacitySnapshotPostgres$' -count=1 -v
   ```

   It must prove zero-node queued demand and that scheduling converts one queue
   item into one provisioning Attempt without double counting.
3. Deploy the session API and run `make capacity-smoke`. This runs a real
   Firecracker lifecycle first, then validates demand and metrics output.
4. Run `make helm-check` for Service, port, annotation, or deployment changes.

## Pass criteria

- The verifier prints `Ampule capacity and observability verified`.
- Collection success is `1`, completed phase histograms are nonempty, and the
  demand response contains a measured local execution profile.
- No high-cardinality product identity appears as a metric label.
- `/healthz`, `/readyz`, successful `/metrics`, and empty command polls remain
  excluded from routine request logs.


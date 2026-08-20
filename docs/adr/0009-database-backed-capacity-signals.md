# ADR 0009: derive capacity signals from product truth

Status: accepted

## Context

Ampule must scale execution hosts from zero. Node utilization alone cannot see a
durably accepted Request when no node exists, and Kubernetes does not own
Session or Attempt state.

## Decision

PostgreSQL remains authoritative for autoscaling demand. The session API
publishes a repeatable-read aggregate at
`GET /internal/v1/capacity/demand`, grouped only by execution pool and immutable
execution-profile revision. Each group contains:

- unscheduled accepted Requests and the oldest queue timestamp;
- active Attempt phase counts;
- ready, busy, draining, and offline node counts;
- registered slots and immediately eligible slots.

An accepted Request with no Attempt is queued. An accepted Request that already
owns a provisioning Attempt is not counted again as queued demand.

Before a first node pins a Session to a measured profile, its demand uses the
reserved `unassigned` profile. AWS v1 permits one administrator-selected runtime
profile per execution pool, so the pool operator can map that demand to the
pool's configured AMI/runtime profile without inventing per-Session Kubernetes
objects.

`/metrics` exposes the same bounded pool/profile aggregates plus cumulative
lifecycle duration histograms and scheduler outcomes. Session, Request,
Attempt, checkpoint, and node IDs are forbidden as metric labels.

The internal endpoint is not a public product resource. It shares the local
development listener until the authenticated private node/operator listener is
implemented; that remains a production gate.

## Consequences

- zero-node backlog is visible without request parking or Kubernetes CRDs;
- multiple API replicas report the same database-backed gauges and histograms,
  so global series must be aggregated with `max`, not `sum`;
- the current histogram collector reads retained lifecycle rows at scrape time.
  Durable rollups can replace that query if measured retention makes it costly,
  without changing metric names or the autoscaling contract.


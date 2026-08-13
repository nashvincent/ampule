---
name: verify-portable-checkpoints
description: Verify Ampule's fenced, content-addressed workspace checkpoint upload and cold-restore boundary.
---

# Verify portable workspace checkpoints

## When this applies

Use this skill for changes under `internal/checkpointartifact`, checkpoint
state transitions in `internal/store/postgres`, checkpoint commands in
`internal/nodeagent`, migration `0006`, the local checkpoint store, or
`scripts/verify-portable-checkpoints.sh`.

## Durability boundary

`run.exited` only says the guest process stopped after syncing `/workspace`.
The public Request must remain nonterminal, and the session and node must stay
fenced, until one immutable checkpoint manifest and its referenced blob are
uploaded and atomically committed. Only that commit may advance
`latest_checkpoint_id`, terminalize the Request, and release placement.

Object-store credentials are execution-node authority. They must never enter
the guest, a VSOCK command, `/workspace`, native JSONL, API replay, the
node-agent environment, or logs.

## Validation loop

1. Run `make check`. Focused tests must cover deterministic artifact hashes,
   idempotent puts, corruption rejection, exact restore descriptors, duplicate
   terminal events, commit fencing, monotonic latest checkpoint, failure
   preservation, and scheduler restore payloads.
2. Run the opt-in PostgreSQL checkpoint tests against the local database using
   the repository's documented `AMPULE_TEST_DATABASE_URL` flow. That suite
   must force checkpoint failure and prove it preserves the previous committed
   restore point.
3. Run `make helm-check` and confirm MinIO is local-development infrastructure
   only. Production nodes must use an organization-owned S3 endpoint/bucket;
   do not present in-cluster MinIO as a production topology.
4. Run `make mvp-up`, then `make checkpoint-smoke`.

## Runtime proof

The real Firecracker proof must:

- query trusted local PostgreSQL for Request 1's exact checkpoint, generation,
  manifest key/digest, object digest/size, and lifecycle records, and prove the
  Request completed only after that checkpoint committed;
- validate content-addressed key relationships and the local manifest, blob,
  and mutable ext4 digests before moving only that exact mutable disk aside and
  corrupting only that exact cache blob;
- restart the node, start Request 2 in a different attempt, repair the corrupt
  blob from object storage, and read a unique marker from the cold restore;
- advance to a second committed checkpoint;
- order `attempt.checkpointing` before `checkpoint.committed`, and
  `checkpoint.committed` before terminal `attempt.stopped` release;
- prove storage credentials are absent from process environment, execution
  data, unit configuration, logs, and native replay without printing values;
  and
- leave no Firecracker process behind.

Do not accept a same-node continuation with its old mutable disk still present
as proof of portability.

The runtime smoke deliberately exercises successful object upload and cold
restore without destructively stopping the shared local object store. The
forced-failure preservation invariant is covered by the real PostgreSQL suite.

## Failure loop

Classify failures as guest quiescence, artifact creation, object upload,
control-plane commit fencing, scheduler restore selection, cache verification,
materialization, or cleanup. Fix the failing layer and repeat its focused test
before rerunning the full real-microVM proof.

Never weaken a failure into a warning and never diagnose by printing storage
credentials.

## Done checklist

- [ ] Static, unit, race, and PostgreSQL integration tests pass.
- [ ] Helm lint/render pass.
- [ ] Request completion is gated on checkpoint commit.
- [ ] Exact local state removal still cold-restores the next attempt.
- [ ] Corrupt cache data is never trusted.
- [ ] Storage credential absence is proven.
- [ ] No Firecracker process remains.

## Final report

Report the commands, session ID, distinct attempt IDs, successive checkpoint
IDs, and the final verifier success line. Do not report “should work.”

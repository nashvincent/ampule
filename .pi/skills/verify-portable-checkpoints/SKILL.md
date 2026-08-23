---
name: verify-portable-checkpoints
description: Verify Ampule's fenced, content-addressed workspace checkpoint upload and cold-restore boundary.
---

# Verify portable workspace checkpoints

## When this applies

Use this skill for changes under `internal/checkpointartifact`, checkpoint
state transitions in `internal/store/postgres`, checkpoint commands in
`internal/nodeagent`, migrations `0006` and `0008`, execution-profile
propagation, the local checkpoint store, or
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

Every new checkpoint uses manifest schema version 2 and carries the complete
sealed execution profile pinned to the session and attempt. Restore requires
exact equality with the receiving node's local profile. Schema version 1 has no
profile and is accepted only as a controlled upgrade path for existing
pre-release artifacts; a successful continuation must produce version 2.
The profile includes both the guest-kernel and guest-image content digests.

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

Cache-GC changes must additionally prove that the configured absolute cap and
filesystem high/low watermarks are validated, young and unknown-format files
are retained, enumeration failures delete nothing, and GC serializes with
active upload/materialization. The runtime verifier installs one old sparse
cache-only object above the local cap, restarts the idle node, and requires the
startup pass to remove only that object before registration.
The node-local loopback metrics endpoint must record restore success,
corrupt-cache repair, startup GC outcome, and deleted bytes without identity
labels.

## Runtime proof

The real Firecracker proof must:

- query trusted local PostgreSQL for Request 1's exact checkpoint, generation,
  manifest key/digest, object digest/size, and lifecycle records, and prove the
  Request completed only after that checkpoint committed;
- prove the session, attempt, registered node, and version-2 manifest carry the
  same valid execution-profile revision, and the attempt names the current
  node process incarnation;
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
- prove startup cache GC removes an old over-cap cache object without touching
  the mutable workspace or committed object store.

Do not accept a same-node continuation with its old mutable disk still present
as proof of portability.

For execution-profile, placement, fencing, or cross-node restore changes, add
the stronger two-host proof:

- node A commits Request 1 and its version-2 checkpoint;
- drain node A and make it unavailable before Request 2 is scheduled;
- start node B with the same sealed profile but without A's mutable workspace
  or checkpoint cache;
- prove Request 2 has distinct node, incarnation, and attempt IDs, names
  Request 1's checkpoint as `restored_checkpoint_id`, downloads it from the
  shared object store, and reads the marker; and
- prove Request 2 advances to a newer committed checkpoint and neither host
  leaves a Firecracker process behind.

A different node ID without removal of node-local session/cache state is not a
cross-node durability proof.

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
- [ ] Version-2 manifest profile exactly matches session, attempt, and node.
- [ ] Attempt ownership is fenced to the current node process incarnation.
- [ ] When applicable, an independent node restores without node A's local state.
- [ ] Corrupt cache data is never trusted.
- [ ] Storage credential absence is proven.
- [ ] No Firecracker process remains.

## Final report

Report the commands, session ID, distinct attempt IDs, successive checkpoint
IDs, and the final verifier success line. Do not report “should work.”

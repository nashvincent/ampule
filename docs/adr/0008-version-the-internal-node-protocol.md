# ADR 0008: Version the internal node protocol

Status: Accepted  
Date: 2026-08-20

## Context

The session API and node agent communicate through `/internal/v1`. Before this
decision, the checked-in `pkg/protocol/node/v1` package described an obsolete
envelope. The actual handlers, client, store, and node agent each defined parts
of the wire contract independently.

The URL contained `v1`, but peers did not negotiate it. A new control plane
could therefore deliver a command that an old node did not understand. The old
node could also send a result shape that the new control plane interpreted
incorrectly. Incarnation fencing protects ownership; it does not solve wire
compatibility.

## Decision

`pkg/protocol/node/v1` is the single wire contract for:

- registration and capacity;
- command delivery and acknowledgement;
- attempt start and control payloads;
- native-event acceptance; and
- checkpoint creation and result publication.

Every internal node request sends
`X-Ampule-Node-Protocol-Version: 1`. Every response sends the same header. The
control plane rejects a missing or different version with `426 Upgrade
Required` before it reads the request body or mutates state. The node rejects a
response that omits or changes the negotiated version.

Protocol v1 is closed. Adding a command, changing field meaning, or making a
required field optional requires a new protocol version. Both endpoints reject
unknown JSON fields and trailing JSON values.

The process-incarnation header remains separate. The protocol version says how
to parse a request. The incarnation says which process owns the node. Neither
header authenticates the caller.

## Upgrade rule

Ampule is pre-release and supports one exact node protocol version at a time.
A mixed-version rolling upgrade is not supported.

For a protocol change, an operator must:

1. stop new request admission or leave requests queued;
2. drain every execution node;
3. wait for active attempts to commit checkpoints;
4. mark the empty nodes offline;
5. deploy the matching control plane and node-agent versions; and
6. let nodes re-register before scheduling resumes.

A future release can support rolling upgrades only after the control plane
advertises and tests an explicit version overlap. Path names or tolerant JSON
decoding are not compatibility mechanisms.

## Consequences

- Version skew fails before durable state changes.
- The shared types make command and result changes visible to both endpoints at
  compile time.
- A node cannot silently continue against an old server that omits the version
  header.
- Pre-release protocol upgrades require a coordinated drain window.
- Cryptographic node enrollment and a private node listener remain separate
  production requirements.


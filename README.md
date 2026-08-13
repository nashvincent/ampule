# Ampule

Ampule is a self-hosted execution plane for durable, interactive agent sessions. The public resource is an `AgentSession`; Firecracker microVMs are disposable execution attempts behind it.

New contributors and coding agents must start with [CLAUDE.md](CLAUDE.md).
The maintained product, architecture, status, roadmap, and work ownership
documents are indexed in [docs/README.md](docs/README.md).

The eventual product runs Claude Code, Codex, Pi, or a custom Linux process in an organization's own infrastructure. The local MVP implements raw Linux processes, Pi, and Claude Code while exercising the real control-plane and microVM boundaries.

## What works now

- Create and inspect a durable session in PostgreSQL.
- Submit multiple raw Linux-process, Pi, or Claude Code requests to that session.
- Schedule each request onto an execution node outside Kubernetes.
- Register multiple execution-node processes with immutable execution profiles
  and place a session only on nodes that exactly match its pinned profile.
- Fence every internal node mutation to a random process incarnation, so a
  restarted node agent cannot accept or mutate its predecessor's work.
- Drain a node without assigning new work while its active attempt reaches the
  checkpoint boundary, then take the empty node offline.
- Boot a fresh Firecracker microVM per request and communicate over VSOCK.
- Replay the guest's native JSON records over SSE without normalization.
- Send UTF-8 stdin, EOF, or cancellation to a running request.
- Commit the session's ext4 `/workspace` to a content-addressed object-store
  checkpoint before exposing an executed Request as terminal.
- Cold-restore the latest committed checkpoint into a fresh mutable disk
  without trusting stale node-local session or cache state.
- Pause and resume at request boundaries.
- Run Pi 0.84.1 from the immutable guest image and preserve its native session files under `/workspace/.ampule/pi`.
- Continue the same Pi conversation in a replacement microVM and replay Pi's native JSONL as `event: harness` records.
- Give Pi deterministic local model access through a pinned `dwmkerr/mock-llm` service behind an attempt-bound relay.
- Run the official Claude Code 2.1.227 CLI headlessly with `claude -p`, while preserving its native stream-JSON records unchanged.
- Preserve Claude Code's config, transcript, and session state under `/workspace/.ampule/claude` and explicitly resume it in a replacement microVM.
- Give Claude Code deterministic Anthropic Messages access through a strict loopback-only development endpoint behind the same relay.
- Bind each model-using attempt to one immutable route revision and model allowlist.
- Strip guest-provided authority at the relay and inject node-owned credentials from systemd credential files.
- Restrict credentialed relay traffic to the selected protocol's inference endpoint and allowed model, with small per-attempt concurrency/rate circuit breakers.
- Restrict guest-to-host traffic at the TAP to relay port `18083`; IPv6 is disabled on both sides so link-local traffic cannot bypass the policy, and the upstream mocks, Lima SSH, and every other listening host service are unreachable from a guest.

The guest calls `sync()` before `run.exited`, but that event is not the public
durability boundary. The Request remains nonterminal and its attempt remains
fenced while the node tears down Firecracker, deterministically compresses the
closed ext4 disk, uploads the immutable blob and manifest, and commits their
digests in PostgreSQL. Only that atomic commit advances
`latest_checkpoint_id`, applies the terminal Request outcome, and releases the
session and node. A later attempt verifies the manifest, compressed blob, and
materialized ext4 digest before boot.

On first placement the scheduler pins the selected node's sealed execution
profile to the `AgentSession`. The same full profile is persisted on every
`ExecutionAttempt`, sent to the node before boot, and embedded in every new
checkpoint manifest. Architecture, guest kernel and image bytes, guest supervisor and
protocol, workspace format, and harness versions therefore remain one exact
compatibility chain across nodes. A version-1 manifest without a profile is
accepted only to upgrade existing pre-release checkpoints; all new manifests
are version 2 and require exact profile equality.

A node ID is stable, but each node-agent process has a random incarnation ID.
Every internal registration, heartbeat, command, event, drain/offline call,
and checkpoint result is fenced by that incarnation. The ID is not a secret or
an authentication mechanism; it prevents an old process from mutating work
after a replacement incarnation owns the node.

Process termination is not a graceful drain. A maintenance or scale-in
controller must request drain, wait for the active checkpoint boundary, mark
the empty node offline, and then stop the node agent or host.

MinIO is included solely as S3-compatible local development infrastructure.
Production execution nodes use an organization-owned S3 bucket or compatible
service, with endpoint, bucket, and node-local credentials kept outside the
guest. The control plane stores only checkpoint metadata; storage credentials
never enter VSOCK, `/workspace`, native replay, or node commands.

## Local topology

```text
Rancher Desktop Kubernetes
├── session-api ── PostgreSQL (checkpoint metadata and restore pointer)
├── MinIO checkpoint store (local development only, port 19090)
└── execution-pool-operator ── watches ExecutionPool
          ↑ outbound HTTP polling
Lima firecracker-lab (not a Kubernetes node)
├── pinned mock-llm 0.1.29 on loopback 127.0.0.1:19081
├── strict Anthropic Messages mock on loopback 127.0.0.1:19082
├── model relay on TAP 172.16.0.1:18083
│   ├── Unix control socket: bind source IP + attempt to one route revision
│   └── systemd credentials: inject upstream authority outside the microVM
└── ampule-node-agent + node-owned object-store credentials
    ├── immutable content-addressed checkpoint cache
    └── firewalled host-only TAP 172.16.0.0/30
        └── Firecracker → one request microVM at a time
            ├── immutable Ampule guest image
            ├── VSOCK guest supervisor
            ├── mutable /workspace restored from the committed checkpoint
            └── Pi or Claude Code → assigned relay path only
```

Kubernetes manages the slow infrastructure configuration. Session, request, attempt, command, and native-event truth lives in PostgreSQL—not CRDs.

The administrator route catalog is shared by the session API and relay. The
session API persists only a safe binding: route ID, deterministic revision,
protocol, default model, and allowed models. It does not persist the upstream
URL or credential reference. Before boot, the node agent asks the relay over a
Unix socket to bind the guest source IP and exact attempt to that revision. The
relay then preserves the harness's native HTTP protocol and streaming while
removing guest authority and adding the configured upstream credential.
It does not translate protocols or become an organizational model gateway. It
only recognizes the native inference endpoint and top-level `model` field needed
to keep an untrusted guest inside its assigned route; tenant quotas, usage
accounting, and broader policy stay with the organization's existing gateway.

## Prerequisites

- macOS/Apple Silicon capable of nested virtualization
- Rancher Desktop with Kubernetes and service forwarding enabled
- a Lima instance named `firecracker-lab` with writable `/dev/kvm`
- Firecracker, the lab kernel, and the Ubuntu base rootfs already present under `~/microvm-lab` inside Lima
- Go 1.25+, `kubectl`, `docker`, `limactl`, `curl`, and `jq`

The current local service unit names the Lima user and ARM64 artifact paths explicitly. General host detection and artifact download are packaging work after this proof.

## Start and verify

```sh
make check
make helm-check
make mvp-up IMAGE_TAG=local
make mvp-smoke
```

`make mvp-up` builds the versioned guest image in Lima, builds/deploys the control plane to Rancher Desktop, installs the node agent as a systemd service, and checks the Kubernetes workloads.

`make model-relay-smoke` runs the raw-process, Pi, and Claude Code suites.
`make checkpoint-smoke` runs the narrowly scoped portable-checkpoint proof.
`make mvp-smoke` runs both. They boot real microVMs and prove:

1. request one writes a unique marker to `/workspace`;
2. request two uses a different attempt and reads that marker;
3. a live request receives stdin;
4. a long request reaches `cancelled`;
5. native SSE replay contains the expected output;
6. repeated pause/resume calls are safe; and
7. no Firecracker process remains afterward;
8. Pi request one stores native conversation state under `/workspace`;
9. Pi request two uses a different microVM and receives the prior user and assistant history; and
10. the Pi provider rejects a forged resume that omits the prior assistant response;
11. Claude Code request one stores its native session under `/workspace`;
12. Claude Code request two uses a different microVM and sends the prior user and assistant history to the model endpoint;
13. the Claude model endpoint rejects a forged resume that omits the prior assistant response;
14. a real guest can reach the relay but not SSH or the retired direct model ports, including over IPv6 link-local traffic;
15. Claude's upstream accepts only the exact node-owned credential injected by the relay;
16. upstream credentials do not occur in execution data, non-secret configuration, native-event replay, logs, or the node-agent environment; and
17. no Firecracker process remains after the combined proof;
18. Request completion is gated on an exact committed manifest/object tuple
    queried from trusted local PostgreSQL;
19. after only that validated mutable disk is moved aside and only its exact
    cache blob is corrupted, a restarted node repairs the cache from object
    storage and cold-restores the marker in a distinct attempt;
20. the second attempt names the prior checkpoint as its restore source and
    advances to a newer checkpoint with ordered lifecycle records; and
21. the session, attempt, registered node, and version-2 manifest contain one
    exact execution-profile revision, while the attempt is owned by the
    registered node incarnation; and
22. checkpoint credentials are absent from the node environment, execution
    data, service definition and logs, and native replay.

Changes to multi-node placement, execution profiles, fencing, or draining also
require a two-host acceptance proof. Node A must commit Request 1, then be
drained and unavailable; node B, with no copy of A's mutable workspace or
cache, must restore that exact checkpoint from shared object storage for
Request 2. The database must show distinct node, incarnation, and attempt IDs,
one pinned profile revision, the exact restore pointer, and a newer committed
checkpoint. A second attempt on the same host is not cross-node proof.

The API is available at `http://127.0.0.1:18080` after startup. Its implemented contract is [api/openapi/v1.yaml](api/openapi/v1.yaml).

## Useful commands

```sh
make guest-build    # build the immutable v0.7.2 guest image in Lima
make deploy         # deploy only the Kubernetes control plane
make model-relay-lab-setup   # install the TAP, loopback mocks, relay, and dev credentials
make model-relay-lab-status  # inspect the host-only network, mocks, and relay
make pi-lab-setup             # compatibility alias for the shared relay setup
make claude-lab-setup         # compatibility alias for the shared relay setup
make node-deploy    # rebuild/install/restart the Lima node agent
make node-status    # inspect the node-agent systemd unit
make two-node-lab-setup  # prepare an independent, stopped second Lima node
make smoke          # verify Kubernetes workloads and ExecutionPool
make raw-smoke      # run the raw-process Firecracker proof
make pi-smoke       # run the two-microVM Pi continuation proof
make claude-code-smoke  # run the two-microVM Claude Code continuation proof
make model-relay-smoke  # run all suites plus credential/firewall assertions
make checkpoint-smoke   # run the portable object-store cold-restore proof
make two-node-smoke     # restore a checkpoint after stopping node A entirely
make mvp-smoke      # run relay-aware and portable-checkpoint proofs
```

Every Kubernetes command pins `--context rancher-desktop`. The safety script also requires its API server to be on loopback, so these local targets refuse an EKS or other remote context.

## Honest MVP limits

- raw-process, Pi, and Claude Code harnesses only; the Codex adapter comes later;
- each execution node has capacity for one active attempt; the standard local
  topology and `make mvp-smoke` still use one fixed ARM64 Lima node, while the
  control plane's placement, profile, incarnation, and drain foundations are
  multi-node aware;
- checkpoints use one full compressed ext4 image per executed Request; no
  changed-block layers, periodic sealing, retention, garbage collection, or
  mid-request CPU/RAM recovery yet;
- Pi and Claude Code use deterministic local model responses; the development credentials prove relay ownership but are not real provider credentials;
- harness continuation occurs at Request boundaries; mid-request approvals and interactive input are not implemented yet;
- the guest has no external egress and can reach only the node-local model relay;
- the first relay slice supports static-header authentication and fixed per-attempt circuit breakers only, not workload identity, mTLS, rotating credentials, tenant quotas, or usage accounting;
- route and model policy exists, but tenant identity, per-tenant policy, and tenant isolation are not implemented yet;
- UTF-8 JSON/SSE streams only, not binary PTY/WebSocket traffic;
- local PostgreSQL and MinIO credentials and LoadBalancer exposure are development-only;
- close/delete/retention APIs are not implemented in this slice.

Design decisions are recorded under [docs/adr](docs/adr), including the
portable Request-boundary checkpoint contract in
[ADR 0006](docs/adr/0006-portable-content-addressed-workspace-checkpoints.md)
and multi-node compatibility and fencing in
[ADR 0007](docs/adr/0007-execution-profile-incarnation-drain.md).

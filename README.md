# Ampule

Ampule is a self-hosted execution plane for durable, interactive agent sessions. The public resource is an `AgentSession`; Firecracker microVMs are disposable execution attempts behind it.

The eventual product runs Claude Code, Codex, Pi, or a custom Linux process in an organization's own infrastructure. The local MVP implements both raw Linux processes and Pi while exercising the real control-plane and microVM boundaries.

## What works now

- Create and inspect a durable session in PostgreSQL.
- Submit multiple raw Linux-process or Pi requests to that session.
- Schedule each request onto an execution node outside Kubernetes.
- Boot a fresh Firecracker microVM per request and communicate over VSOCK.
- Replay the guest's native JSON records over SSE without normalization.
- Send UTF-8 stdin, EOF, or cancellation to a running request.
- Preserve the session's ext4 `/workspace` across disposable microVMs.
- Pause and resume at request boundaries.
- Run Pi 0.84.1 from the immutable guest image and preserve its native session files under `/workspace/.ampule/pi`.
- Continue the same Pi conversation in a replacement microVM and replay Pi's native JSONL as `event: harness` records.
- Give Pi deterministic local model access through a pinned `dwmkerr/mock-llm` service reachable only over a host-only TAP.

The guest calls `sync()` before `run.exited`. That terminal event therefore means the workspace boundary is durable on the local execution node before Firecracker is torn down.

## Local topology

```text
Rancher Desktop Kubernetes
├── session-api ── PostgreSQL
└── execution-pool-operator ── watches ExecutionPool
          ↑ outbound HTTP polling
Lima firecracker-lab (not a Kubernetes node)
├── pinned mock-llm 0.1.29 on 172.16.0.1:18081
└── ampule-node-agent + host-only TAP 172.16.0.0/30
    └── Firecracker → one request microVM at a time
        ├── immutable Ampule guest image
        ├── VSOCK guest supervisor
        ├── persistent per-session /workspace disk
        └── raw process or Pi → host-only model endpoint
```

Kubernetes manages the slow infrastructure configuration. Session, request, attempt, command, and native-event truth lives in PostgreSQL—not CRDs.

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
make mvp-up IMAGE_TAG=local
make mvp-smoke
```

`make mvp-up` builds the versioned guest image in Lima, builds/deploys the control plane to Rancher Desktop, installs the node agent as a systemd service, and checks the Kubernetes workloads.

`make mvp-smoke` runs the raw-process and Pi suites sequentially. It boots real microVMs and proves:

1. request one writes a unique marker to `/workspace`;
2. request two uses a different attempt and reads that marker;
3. a live request receives stdin;
4. a long request reaches `cancelled`;
5. native SSE replay contains the expected output;
6. repeated pause/resume calls are safe; and
7. no Firecracker process remains afterward;
8. Pi request one stores native conversation state under `/workspace`;
9. Pi request two uses a different microVM and receives the prior user and assistant history; and
10. the provider rejects a forged resume that omits the prior assistant response.

The API is available at `http://127.0.0.1:18080` after startup. Its implemented contract is [api/openapi/v1.yaml](api/openapi/v1.yaml).

## Useful commands

```sh
make guest-build    # build the immutable v0.6.2 guest image in Lima
make deploy         # deploy only the Kubernetes control plane
make pi-lab-setup   # install the host-only TAP and pinned local model service
make pi-lab-status  # inspect the host-only network and model services
make node-deploy    # rebuild/install/restart the Lima node agent
make node-status    # inspect the node-agent systemd unit
make smoke          # verify Kubernetes workloads and ExecutionPool
make raw-smoke      # run the raw-process Firecracker proof
make pi-smoke       # run the two-microVM Pi continuation proof
make mvp-smoke      # run both end-to-end suites sequentially
```

Every Kubernetes command pins `--context rancher-desktop`. The safety script also requires its API server to be on loopback, so these local targets refuse an EKS or other remote context.

## Honest MVP limits

- raw-process and Pi harnesses only; Claude Code and Codex adapters come later;
- one fixed ARM64 Lima execution node with one active attempt;
- workspace durability is node-local, not uploaded to S3 and not crash-safe across node loss;
- no layered checkpoints, periodic dirty-block sealing, or mid-request recovery yet;
- Pi uses deterministic local model responses, not real provider credentials;
- Pi continuation occurs at Request boundaries; mid-request Pi approvals and interactive input are not implemented yet;
- the guest has no external egress, and credential brokerage is not implemented yet;
- no auth or tenant isolation policy;
- UTF-8 JSON/SSE streams only, not binary PTY/WebSocket traffic;
- local PostgreSQL credentials and LoadBalancer exposure are development-only;
- close/delete/retention APIs are not implemented in this slice.

Design decisions are recorded under [docs/adr](docs/adr). The next engineering milestone is a content-addressed, asynchronously uploaded workspace checkpoint manifest so a session can cold-resume on another execution node.

# Ampule

> Ampule is the current project name. The product boundary is stable even if the brand evolves.

Ampule is a self-hosted execution plane for durable, interactive agent sessions. It will run Claude Code, Codex, Pi, or a custom Linux process in disposable Firecracker microVMs while preserving workspace and harness state across attempts.

## Current milestone: M0

M0 is a deliberately small walking skeleton:

- a session API process with health, readiness, and harness-discovery endpoints;
- an actual Kubernetes operator for a single slow-moving `ExecutionPool` resource;
- versioned Go contracts for the public domain, node protocol, and guest protocol;
- the initial PostgreSQL schema;
- a Helm chart and a local-only deployment workflow;
- hard guards that refuse to target an EKS context.

M0 does **not** launch Firecracker or claim durable session behavior. That first vertical slice is M1.

## Local topology

```text
Rancher Desktop Kubernetes
├── session-api
└── execution-pool-operator ── watches ExecutionPool

Lima firecracker-lab (M1)
└── node-agent ── outbound connection ──> session-api
    └── Firecracker ──> one AgentSession microVM
```

Execution nodes deliberately do not join Kubernetes.

The frozen decisions behind this shape live in [`docs/adr`](docs/adr).

## Prerequisites

- Go 1.24 or newer
- Rancher Desktop with Kubernetes enabled
- Docker context `rancher-desktop`
- `kubectl`

The Makefile uses Rancher Desktop's bundled Helm binary, so a global Helm installation is unnecessary on macOS.

## Commands

```sh
make check
make build
make deploy
make smoke
```

Every Kubernetes command uses `--context rancher-desktop`. `scripts/require-local-context.sh` additionally verifies that the API server is on loopback. A production or remote context is rejected even if passed explicitly.

To inspect the API locally:

```sh
kubectl --context rancher-desktop -n ampule-system port-forward service/session-api 8080:8080
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/v1/harnesses
```

## Next milestone

M1 implements one honest path end-to-end:

```text
create session
→ submit a raw-process request
→ lease the local Lima execution node
→ boot one Firecracker microVM
→ stream native output
→ checkpoint /workspace and /session
→ destroy the VM
→ restore into a fresh VM
```

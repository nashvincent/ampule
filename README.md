# Ampule

Ampule is a self-hosted execution plane for durable agent sessions. It runs Pi,
Claude Code, and custom Linux processes in disposable Firecracker microVMs
inside infrastructure that you own.

> **Project status:** early. The local multi-node prototype is verified. AWS
> packaging is implemented and checked locally, but has not been deployed or
> tested on AWS. Do not use it for production or untrusted users.

## Why Ampule

Agent harnesses need more than a generic sandbox API. They need a durable
session that survives disposable compute:

- send multiple requests to one agent session;
- stream each harness's native JSONL output;
- provide input and cancel active work;
- checkpoint the workspace before reporting completion; and
- restore the session in a new microVM, including on another execution node.

Ampule is not an LLM gateway. A small node-local relay gives the guest
secretless access to an organization's existing gateway or provider endpoint.
AWS v1 supports an already-authenticated private gateway; it intentionally
does not put provider-secret access on the shared EC2 host role.

## Architecture

```text
API / CLI / UI
      |
Session API + scheduler (Kubernetes)
      |  PostgreSQL metadata
      |
Dedicated execution nodes (outside Kubernetes)
      |  S3-compatible workspace checkpoints
      |
Firecracker -> guest supervisor -> Pi / Claude Code / process
      |
Attempt-bound relay -> organization LLM gateway or provider
```

The public resource is an `AgentSession`. Each `Request` gets a fresh
`ExecutionAttempt` microVM. Successful completion requires a committed workspace
checkpoint. Infrastructure loss or checkpoint failure preserves the previous
restore point.

See [product](docs/product.md), [architecture](docs/architecture.md), and
[current state](docs/current-state.md) for the maintained contract and
implementation status.

## What works

- Raw Linux process, Pi 0.84.1, and Claude Code 2.1.227 adapters
- Firecracker isolation with a versioned VSOCK guest protocol
- Native harness event streaming and replay
- Content-addressed full-workspace checkpoints
- Verified cold restore on a different Lima execution node
- Exact execution-profile compatibility and node-incarnation fencing
- Database-backed pool/profile demand and bounded Prometheus metrics
- Bounded node-local checkpoint caches with repairable cold misses
- Attempt-bound model access without upstream credentials in the guest
- Local Kubernetes control plane with PostgreSQL and MinIO

An AWS package adds an existing-EKS Helm profile, Terraform modules, a pinned
execution-host AMI build, and a guarded EC2 release proof. Its runtime acceptance
gate is still unrun; see the [AWS runbook](docs/aws-production-runbook.md).

The [current-state document](docs/current-state.md) lists verification evidence
and production blockers. The [roadmap](docs/roadmap.md) records dependency
order without claiming that planned work exists.

## Local development

The current lab targets Apple Silicon and requires:

- Rancher Desktop with Kubernetes;
- Lima with writable nested `/dev/kvm`;
- Firecracker and the Ampule lab assets inside the Lima VM;
- Go 1.25+, Docker, `kubectl`, `helm`, `limactl`, `curl`, and `jq`.

Run the static and unit gates:

```sh
make check
make helm-check
```

Build and start the local system:

```sh
make mvp-up IMAGE_TAG=local
make mvp-smoke
```

The runtime targets operate local Rancher Desktop and Lima resources. Read the
matching verification skill under `.pi/skills/` before running a focused
smoke test.

## Contributing

Start with [CLAUDE.md](CLAUDE.md), even when you are not using Claude Code. It
defines the short read order for humans and coding agents.

Before broad edits, claim an item in the
[contribution map](docs/contribution-map.md). Each item names its dependencies,
owned files, acceptance criteria, and verification route. Architectural changes
also require an ADR under [`docs/adr`](docs/adr).

## Security

Do not deploy the current build as a production security boundary. Node
authentication and private TLS are implemented, but the AWS trust boundary has
not been runtime-verified. Tenant authentication and admission policy are also
unfinished. See [production blockers](docs/current-state.md#production-blockers).

Please report security issues privately to the maintainer instead of opening a
public issue.

## License

Ampule is available under the [MIT License](LICENSE).

# Product

## Mission

Ampule is a self-hosted execution plane for durable, interactive agent
sessions. It runs agent harnesses in isolated microVMs inside infrastructure
that the customer owns.

The initial users are engineering organizations that operate their own LLM
gateway or provider access. They want the same ownership boundary for agent
execution.

## Public product contract

The durable public resource is an `AgentSession`.

An `AgentSession` accepts multiple `Request` objects. Each request runs in one
disposable Firecracker microVM called an `ExecutionAttempt`. A client can:

- create and inspect a session;
- submit a request;
- stream the harness's native JSONL output;
- send input or cancel active work;
- pause at a safe request boundary; and
- resume from the latest committed workspace checkpoint on another node.

Ampule supports explicit harness adapters. The current adapters are Pi, Claude
Code, and a raw Linux process. Codex is planned.

Ampule preserves harness output. It does not translate every harness into one
agent-event schema.

## Product promise

Ampule keeps the logical session durable while its microVMs and execution nodes
remain disposable. A completed request means that Ampule committed its
workspace checkpoint, not only that a process exited.

## Explicit non-goals

Ampule is not:

- a generic Firecracker or container API;
- an LLM gateway, model router, or provider-protocol translator;
- a Kubernetes resource per session, request, or microVM;
- a hosted multi-tenant SaaS control plane;
- a remote filesystem API or changed-file attribution service;
- a promise of exact mid-request recovery or exactly-once external side effects;
- a generic HTTP actor platform; or
- an abstraction over every VM runtime.

The first production target is AWS. The control plane can run in an existing
EKS cluster. Dedicated EC2 execution hosts stay outside EKS.


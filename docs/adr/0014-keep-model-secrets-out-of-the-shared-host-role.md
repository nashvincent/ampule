# ADR 0014: Keep model secrets out of the shared host role

- Status: Accepted
- Date: 2026-08-31

## Context

Unix users and file modes keep materialized model keys away from the
unprivileged node process. They do not isolate an EC2 instance profile: every
host process that can reach IMDS can obtain the same profile credentials. A
profile with `secretsmanager:GetSecretValue` would therefore let a compromised
node process fetch the relay's provider keys directly.

Ampule must remain an execution plane with a dumb, attempt-bound node relay;
it must not become an LLM gateway to hide this problem.

## Decision

The AWS v1 execution-host profile contains only content-addressed checkpoint
S3 access and its S3-scoped KMS permissions. Terraform rejects all model-secret
and model-secret KMS inputs for that shared role.

AWS v1 supports a private organization gateway using
`authentication.type: none`. Static-header credentials remain part of the
relay contract and local runtime, but the AWS package does not claim a secure
delivery mechanism for them. A future implementation must give a separately
isolated credential component its own authority and expose only a narrow
attempt-bound operation to the node/relay. It must not proxy model traffic or
move provider keys into the microVM.

## Consequences

- A compromised node process cannot turn checkpoint IAM into model-secret
  retrieval.
- Direct provider-key use is an explicit AWS release blocker, not hidden in a
  shared-role convenience path.
- Organizations with an already-authenticated private gateway can use AWS v1
  without adding an Ampule model gateway.


---
name: verify-aws-production-package
description: Verify Ampule AWS Terraform, Helm, execution-host AMI, jailer, lifecycle-hook safety, and the guarded ephemeral AWS release proof.
---

# Verify the AWS production package

Use this skill for `deploy/aws`, `deploy/terraform`, AWS Helm values, the
production jailer launcher, ASG lifecycle reconciliation, or the AWS proof.

## Safety boundary

- Static verification and mock-provider Terraform tests must not make AWS API
  calls or require AWS credentials.
- Do not run the real proof against a shared fleet. It terminates exact EC2
  instances and is billable.
- The real proof requires an already-deployed ephemeral stack, every explicit
  identity environment variable, an explicit Kubernetes context, and the exact
  confirmation value enforced by `scripts/verify-aws-production.sh`.
- Never treat Packer validation, Terraform mocks, or a rendered Helm chart as
  proof that nested KVM or an AWS lifecycle hook works.

## Static and contract verification

Run:

```sh
make aws-package-check
```

This runs the full project gates, fail-closed Helm rendering, AMI/package
checks, lifecycle and jailer race tests, and Terraform format, validation, and
mock-provider tests. It also runs `scripts/verify-aws-proof-contract.sh`, which
checks explicit identity, retention, KMS, image-digest, and diagnostics guards,
then runs offline behavioral fixtures for real EC2/ASG response shapes, native
request IDs, terminal-state polling, and mutation-free preflight failures.
These fixtures cannot invoke AWS, Kubernetes, or HTTP clients.
`scripts/verify-terraform.sh` uses Terraform 1.13.5 from
`PATH`, or the `hashicorp/terraform:1.13.5` Docker image without mounting AWS
credentials.

For a release candidate, also run full Packer validation with Packer 1.14.3
and Amazon plugin 1.8.2 as documented in `deploy/aws/ami/README.md`. Generate
and verify the checksum inventory, SPDX SBOM, and provenance statement before
building the AMI.

## Real AWS release gate

Read `docs/aws-production-runbook.md` completely. On an isolated, disposable
AWS deployment, set every variable named by the guarded proof and then run:

```sh
AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances \
  ./scripts/verify-aws-production.sh
```

## Pass criteria

- Terraform tests prove the exact checkpoint prefixes, one module-owned host
  security group, KMS service restrictions, scale-to-zero ASG, fixed ABANDON
  hook, retained-instance policy, and Pod Identity/Helm names.
- The AMI verifier proves pinned artifacts, secretless configuration,
  credential-group separation, KVM ioctl preflight, and fail-closed jailed
  process cleanup.
- Lifecycle race tests prove durable exact-instance fences, all-operation
  heartbeats, retention, concurrent recovery, and inventory-overflow behavior.
- The real proof boots a jailed microVM on nested KVM, checkpoints to SSE-KMS
  S3 under the exact configured key, drains to zero, cold-restores on a
  different EC2 host with request-scoped output evidence, and holds a busy
  externally terminated instance beyond the 300-second hook timeout. It must
  then observe `Terminating:Retained` before the operator performs safe exact
  cleanup.

Report static, Packer, AMI build, and real AWS proof as four separate layers.
If the real proof has not run, production support remains unverified.

---
name: verify-packaging
description: Verify Ampule's Docker images, Helm chart, Rancher Desktop safety guard, Lima installation, and local one-command workflow.
---

# Verify Ampule local packaging

Use this skill for `Dockerfile`, `Makefile`, `deploy/helm`, `deploy/lima`,
`config`, or `scripts` changes.

## Safety boundary

All Kubernetes operations must pin `rancher-desktop`, whose API endpoint must be
loopback (`AGENTS.md`, `README.md`). Never test these targets against an
EKS or other remote context.

## Verification

1. Run `make check` (`Makefile`).
2. `make check` includes `sh -n`/`bash -n` for the packaging scripts and active
   guest-supervisor tests. Add new scripts to `shell-check` when appropriate.
3. Run `make helm-check`. Confirm the rendered MinIO StatefulSet, service,
   storage, and Secret are explicitly local-development infrastructure; the
   production topology uses an organization-owned S3 service.

4. Run `make model-relay-lab-setup` twice. Both runs must preserve pinned
   runtimes and root-owned development credentials while leaving the TAP,
   loopback mocks, and relay active.
5. Run `make mvp-up IMAGE_TAG=verify`, then `make smoke` and
   `make mvp-smoke` (relay/harness plus portable-checkpoint verification).

## Pass criteria

- The context guard prints a loopback `rancher-desktop` endpoint.
- PostgreSQL, session API, operator, and `ExecutionPool/local` are ready.
- The local S3-compatible checkpoint store is ready, and the node receives its
  endpoint/bucket configuration and credentials outside the guest.
- The Lima systemd unit is active and the API is reachable from Lima.
- The pinned Pi service and strict Anthropic Messages mock pass their health
  and broken-history rejection checks.
- The Ampule-owned TAP firewall has one scoped input jump, allows only relay
  port `18083`, and is proven from a real guest rather than by rule inspection alone.
- All real-Firecracker verifiers pass the stages documented in `README.md`.
- A second `make guest-build` succeeds without overwriting the versioned image.

## Report

State exactly which layers ran: static/unit, Helm render, Kubernetes smoke, and
real Firecracker. If local nested virtualization is unavailable, report the
execution proof as blocked—not passed.

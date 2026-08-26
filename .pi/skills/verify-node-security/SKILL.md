---
name: verify-node-security
description: Verify Ampule's private node listener, enrollment, scoped short-lived credentials, transport policy, rotation, and credential non-disclosure.
---

# Verify authenticated node control

Use this skill for `internal/nodeauth`, node enrollment or authorization,
public/private listener routing, node TLS configuration, node signing keys, or
bootstrap-credential delivery.

## Security boundary

- The public product listener must not mount any execution-node route.
- A node ID and incarnation header are fencing data, not credentials.
- Enrollment authenticates one node, execution pool, and process incarnation.
  Every later node call must match all three claims.
- The local PSK is an explicit development bootstrap mechanism. It is not AWS
  workload identity. Static EC2 identity documents are not accepted because
  they are replayable. AWS enrollment uses a single-use database challenge,
  the EC2 instance identity role, and server-derived fleet admission.
- Production node traffic requires HTTPS. Plain HTTP is allowed only by the
  explicit Rancher Desktop/Lima development setting.
- Bootstrap and access credentials stay out of environment values, command
  arguments, logs, guests, workspaces, checkpoints, and native harness output.

## Verification

1. Run `make check`, then:

   ```sh
   go test -race ./internal/nodeauth ./internal/controlplane ./internal/nodeagent
   ```

2. Run the named rotation evidence directly:

   ```sh
   go test ./internal/nodeauth -run '^TestSigningKeyRotation$' -count=1 -v
   ```

   The named test must execute and pass. A successful command that reports
   “no tests to run” is not evidence.

3. For AWS enrollment changes, run the full fake-AWS matrix and the real
   PostgreSQL challenge race:

   ```sh
   go test -race ./internal/nodeauth ./internal/nodeagent ./pkg/protocol/node/v1 -count=1
   AMPULE_TEST_DATABASE_URL=... go test ./internal/store/postgres \
     -run '^TestEnrollmentChallenge.*Postgres$' -count=1 -v
   ```

   The race must produce exactly one successful challenge consumer. Fake AWS
   tests must cover strict STS request parsing, redirects, caller ARN, EC2 and
   Auto Scaling mismatches, policy revision, and upstream failures.

4. Run `make helm-check`. It must render the explicit local profile and the
   complete AWS TLS profile, while rejecting incomplete production settings
   and any production use of the local bootstrap/plaintext exception.

5. Deploy the local chart and node, then run `make node-security-smoke`. The
   verifier deliberately restarts an idle Lima node, so do not run it while a
   Request is active.

6. For route, credential-renewal, fencing, or client changes, also run
   `make raw-smoke`. For execution-profile or cross-node changes, run
   `make two-node-smoke` after updating it to use authenticated node control.

## Pass criteria

- The public listener returns `404` for enrollment and node mutation paths.
- The private listener returns `401` for absent, malformed, forged, expired,
  or claim-mismatched credentials before durable mutation.
- The private listener does not expose public Session routes.
- A freshly restarted Lima node enrolls, obtains an in-memory credential, and
  registers a new incarnation as `ready`.
- The systemd unit loads the bootstrap PSK as a credential file; it does not
  inline the secret or an access token in `Environment=` or `ExecStart=`.
- The actual bootstrap value and Ampule token shape are absent from node and
  control-plane logs, guest/attempt files, and session workspace disks.
- The signing-key tests prove overlap rotation, old-key removal, tamper and
  invalid-claim rejection, protocol binding, bounded lifetime, and expiry.
- AWS tests prove one-use challenge consumption, exact challenge and fleet
  policy revision binding, a constrained regional STS proof, exact EC2
  instance-identity principal parsing, and server-derived ASG, AMI, launch
  template, node ID, and pool admission.
- The verifier prints `Ampule node control-plane security verified`.

## Diagnose

```sh
kubectl --context rancher-desktop -n ampule-system logs deployment/session-api --tail=200
limactl shell firecracker-lab -- \
  journalctl -u ampule-node-agent.service --no-pager -n 200
```

Do not print a credential while diagnosing. Do not weaken a `401` check to any
generic error status, move node routes back onto the public listener, or treat
network isolation as authentication.

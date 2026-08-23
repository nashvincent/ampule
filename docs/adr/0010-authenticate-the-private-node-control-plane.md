# ADR 0010: Authenticate the private node control plane

- Status: Accepted
- Date: 2026-08-23

## Context

Execution nodes can register capacity, claim commands, append native events,
and commit checkpoint results. Those calls mutate authoritative product state.
The node incarnation introduced in ADR 0007 fences overlapping processes, but
it is public identity data rather than proof that the caller may act as that
node.

The original local service placed public session routes and `/internal/v1`
node routes on one listener. A caller that could reach the product API could
therefore also reach the unauthenticated node API. This is unsuitable for a
self-hosted production execution plane.

Ampule needs one contract that works for a local Lima lab and for execution
hosts in an AWS Auto Scaling Group. The local path must remain easy to operate,
but it must not turn an insecure development exception into a production
default.

## Decision

### Separate listeners

The session API serves public product routes on one listener and node control
routes on a second listener. Public routing does not mount node enrollment,
registration, heartbeats, command delivery, native-event, drain/offline, or
checkpoint-result endpoints. The node listener does not mount public session
routes.

The node listener belongs on a private network path reachable by execution
hosts and the infrastructure operator, not on the public product ingress.
Network separation is defense in depth; it does not replace authentication.

### Bootstrap, then use a short-lived credential

A node enrolls once per process incarnation. Successful enrollment returns a
short-lived, signed bearer credential bound to exactly:

- the stable node ID;
- the execution pool; and
- the process incarnation ID.

Every subsequent node call must present that credential. The control plane
matches its claims to the route, incarnation header, and request identity
before reading a mutation body or changing durable state. Existing PostgreSQL
incarnation fences remain authoritative after authentication. The node keeps
the credential only in memory and renews it before expiry. It never places a
bootstrap credential or access token in a guest, workspace, checkpoint,
process environment, or log.

Signing keys have explicit IDs. The active key signs new credentials, while
retained previous keys verify credentials until their short lifetime ends.
Rotation removes an old key only after every control-plane replica has loaded
the overlap set and the maximum credential lifetime has elapsed. Focused tests
cover overlap, retirement, tampering, expiry, and invalid claims.

### Enrollment mechanisms

The local lab uses an explicit high-entropy pre-shared bootstrap credential.
The node receives it through a systemd credential file, not an environment
variable or command argument. Local PSK enrollment is a development mechanism,
not an AWS fleet identity.

Static EC2 instance identity documents are deliberately not an enrollment
mechanism. Their signatures prove AWS provenance but not current possession;
a copied document is replayable and does not authorize an Auto Scaling Group,
execution pool, AMI, or network boundary.

The AWS profile will use a short-lived server challenge bound to node,
incarnation, pool request, audience, and protocol. The instance must answer it
with a narrowly constrained SigV4-signed STS `GetCallerIdentity` request using
the EC2 instance identity role. The control plane then derives admission from
server-side AWS state: account, region, expected Auto Scaling Group, instance
ID, AMI, and pool mapping. A challenge is single-use and expires quickly.
Requested pool data is never its own authority. This mechanism remains
planned; the Helm chart fails closed when the local profile is disabled until
it and node-listener TLS are implemented and verified on EC2.

### Transport rule

HTTPS is the default and required production transport for enrollment and all
node calls. TLS protects bootstrap material, bearer credentials, commands, and
results in transit. A deployment must fail closed if the node listener has no
TLS configuration.

The Rancher Desktop and Lima lab may use plain HTTP only when an explicit
local-insecure setting is enabled. Its listener remains local/private and its
credential is generated for that lab. This exception must not appear in the
AWS deployment profile.

## Consequences

- The public API can no longer be used to probe or invoke execution-node
  mutations.
- Possession of a node ID or incarnation ID grants no authority.
- Revoking a bootstrap mechanism stops new enrollment; revoking a signing key
  invalidates credentials signed by that key.
- Key overlap permits signing-key rotation without interrupting healthy nodes.
- Node credentials are scoped to infrastructure identity, not tenants, models,
  harnesses, or the model relay. Ampule still does not become an LLM gateway.
- The local lab has one deliberate insecure-transport exception. The current
  chart refuses a non-local render until the AWS challenge, fleet admission,
  and TLS profile exist; it cannot be mistaken for a production package.

# ADR 0011: Reconcile AWS execution pools with exact-target operations

- Status: Accepted
- Date: 2026-08-23

## Context

Ampule must turn durable agent demand into disposable EC2 execution capacity.
An operator crash, Kubernetes status conflict, stale demand, failed node boot,
or concurrent infrastructure change must not terminate a busy or unrelated
host. Kubernetes owns slow pool intent, while PostgreSQL owns requests,
attempts, node incarnations, and retirement state.

Generic Auto Scaling desired-capacity decreases do not identify which instance
AWS will remove. A process-local drain record also disappears on restart. Both
are incompatible with Ampule's exact node-incarnation fence.

## Decision

The AWS `ExecutionPool` references one externally provisioned Auto Scaling
Group and immutable launch-template version. The CR is not sufficient
authority: its fleet identity must exactly match the server-owned enrollment
catalog before the operator reads or mutates AWS.

Reconciliation uses a pure planner. Each pass receives one fresh PostgreSQL
demand snapshot, authenticated operational node inventory, the current CR
status, and freshly validated ASG and EC2 evidence. The ordinary capacity
planner returns updated status and at most one scaling action; the lifecycle
planner can return a bounded batch of exact-target operations. The controller
writes status using the CR UID and resource version before external mutation.

Scale-out may only set an absolute desired capacity greater than or equal to
the observed value. Scale-in records a write-ahead operation containing the
exact node ID, node incarnation, and instance ID. Reconciliation then:

1. adds a durable retirement tombstone and prevents new work;
2. waits for active work to finish;
3. records the exact incarnation offline; and
4. terminates that freshly revalidated ASG member with desired-capacity
   decrement enabled.

If demand returns after retirement, Ampule still removes the retired instance
but does not decrement desired capacity. An InService instance that fails to
register within its grace period is replaced with decrement disabled. Pending
and issued phases make both termination paths retryable. A specification
change permanently holds an operation created under an older CR generation.

Retirement applies to the stable node identity, not only one process. A future
incarnation of that node cannot register ready. Offline tombstones remain
durable, but reconciliation inventory returns only live operational nodes plus
batched exact offline operation targets requested by the controller. This retains
crash recovery without allowing historical fleet churn to truncate current
inventory.

The AWS adapter re-describes state before every mutation. It requires the
expected account, region, ASG ARN and ownership tag, immutable launch-template
ID and version, current instance membership and launch time, and explicit
scale-in protection. It never follows a generic scale-down path.

The operator uses a separate file-backed credential for the cluster-only
capacity API. Both client and server reload credential files so projected
Secret rotation does not require a coordinated restart. The deployment runs
exactly one replica until leader election provides exclusive mutation
authority.

The termination hook uses a 300-second heartbeat timeout, default `ABANDON`,
and an ASG retention policy. Every observed termination gets a durable exact
operation. Up to eight validated lifecycle mutations run concurrently so one
slow target does not consume the whole heartbeat window. The initial contract
caps desired capacity at 32 and observed instances/lifecycle records at 64.
The second generation allowance accounts for retained hosts and replacements;
larger evidence sets fail closed instead of overflowing Kubernetes status.

The graceful-drain deadline is not permission to kill a busy host. On expiry,
the operator abandons the hook so AWS retains the instance. Retained recovery
must successfully establish the idempotent registration/drain fence even if
the original fence failed before the deadline. Only fresh exact evidence of
safe completion permits cleanup. Lost acknowledgements are retryable, not
proof that a fence or termination succeeded.

## Consequences

- Controller restart and acknowledgement loss retry an exact operation rather
  than selecting a new victim.
- Stale demand or incomplete generic inventory holds ordinary capacity
  decisions. Independently verified exact-target lifecycle recovery can still
  proceed. Fleet-policy mismatch, invalid target evidence, or Kubernetes
  status conflict prevents the affected mutation.
- Scale-in can be slower than a generic ASG decrease because safe drain and
  durable fences take priority over utilization.
- Infrastructure as code must enable new-instance scale-in protection and
  preserve the exact ownership and launch-template identities.
- Lifecycle-hook fallback is implemented and covered by fake-client/race
  tests. Its behavior on a real ASG remains an unrun production release gate.

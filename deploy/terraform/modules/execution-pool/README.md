# Execution pool module

Creates one non-EKS EC2 execution fleet for an Ampule `ExecutionPool`.

The module accepts an immutable AMI ID, a sha256 execution-profile revision,
and secretless user data. It creates a C8i launch template with nested
virtualization, a scale-to-zero ASG, new-instance scale-in protection, and a
termination lifecycle hook whose timeout result is `ABANDON`. The instance
role can read and write only Ampule checkpoint objects and explicitly listed
credential secrets. Its security group has no ingress and requires explicit
TCP/443 destination CIDRs or AWS-managed prefix lists.

Outputs are deliberately coupled:

- `fleet_catalog_json` is the server-owned enrollment authority mounted by
  `session-api`.
- `execution_pool_manifest_yaml` contains the identical ASG, launch-template,
  and catalog revision for the operator.
- `fleet_catalog_json` carries the exact catalog JSON; it does not contain
  secrets. Create the chart's fleet-catalog ConfigMap from this output without
  rewriting it.

Do not edit or independently regenerate one of these artifacts. Their exact
identity match is the guard against a CR redirecting the operator to an
unapproved fleet.

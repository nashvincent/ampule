# Ampule on an existing EKS cluster

These modules provision Ampule's AWS data plane around an existing EKS
cluster. The control plane stays in EKS. Firecracker execution hosts run in a
separate, scale-to-zero Auto Scaling Group and never join Kubernetes.

```text
existing EKS cluster                  private EC2 fleet
  session-api  ── private TLS ──────> execution host
  pool operator ── exact ASG API ───> C8i + nested KVM
       │                                      │
       └── private Multi-AZ RDS       SSE-KMS S3 checkpoints
```

## Modules

- `modules/aws-foundation` creates private checkpoint storage, private
  Multi-AZ PostgreSQL, and EKS Pod Identity roles and associations.
- `modules/execution-pool` creates one pinned execution fleet, its narrow
  instance role, the operator's exact-ASG mutation policy, a termination hook,
  and the matching fleet catalog and `ExecutionPool` manifest.
- `examples/existing-eks` composes both modules for one default pool.

The modules intentionally do not create EKS, public ingress, DNS, NAT gateways,
VPC endpoints, or organization model gateways. Supply private subnets that
already have the routes or endpoints required to reach EKS, S3, Secrets
Manager, and the configured model endpoints. The example permits TCP/443 only
to the VPC CIDR and regional S3 prefix list. Add explicit CIDRs or prefix lists
for other destinations; prefer an organization egress proxy over `0.0.0.0/0`.

## Prerequisites

- Terraform or OpenTofu 1.7 or newer
- AWS provider 6.61.0 (pinned by the example lock file)
- EKS Pod Identity Agent installed in the existing cluster
- two private subnets in distinct Availability Zones
- a verified Ampule x86_64 execution-host AMI and execution-profile digest
- an organization-owned Terraform state backend with encryption and access
  controls

## Deploy

```sh
cd deploy/terraform/examples/existing-eks
cp terraform.tfvars.example terraform.tfvars
terraform init
terraform plan -out ampule.tfplan
terraform apply ampule.tfplan
```

Then:

1. Materialize the RDS-managed master secret into the Helm chart's expected
   `DATABASE_URL` Kubernetes Secret using the organization's secret operator.
   Terraform never reads the database password into state.
2. Pass the `helm_values` output to Ampule's AWS Helm profile.
3. Mount `fleet_catalog_json` unchanged in `session-api`.
4. Install or upgrade the chart CRD, then apply
   `execution_pool_manifest_yaml`.

The existing-EKS example renders the shipped
`deploy/aws/runtime/cloud-init.yaml.tftpl` contract. It puts only non-secret
deployment coordinates, policy JSON, the private CA certificate, and exact
secret ARNs in user data. The execution role's allowed secret ARNs are derived
from that same JSON file. Runtime credential values remain in Secrets Manager
and never enter Terraform configuration or state.

## Safety properties

- Checkpoint objects are private, versioned, TLS-only, and encrypted by a
  customer-managed rotating KMS key. No automatic object expiration is set.
- PostgreSQL is private, encrypted, Multi-AZ, backed up for at least seven
  days, deletion-protected, and configured to take a final snapshot.
- The fleet starts at zero, uses a pinned AMI and numeric launch-template
  version, has no public IP or inbound security-group rule, requires IMDSv2
  with hop limit one, encrypts EBS, and protects new instances from generic
  scale-in.
- Session API may only inspect enrollment evidence. The operator may observe
  fleets globally where AWS APIs require it, but may mutate only the exact ASG
  ARN created by a pool module.
- Execution hosts may access only `objects/*` in the checkpoint bucket, its
  KMS key, and explicitly supplied credential secrets. Lifecycle hook control
  stays in the central operator role.

Run the module contracts without AWS credentials:

```sh
terraform -chdir=modules/aws-foundation init -backend=false
terraform -chdir=modules/aws-foundation test
terraform -chdir=modules/execution-pool init -backend=false
terraform -chdir=modules/execution-pool test
```

Mock-provider tests prove plan-time invariants. They do not replace the
ephemeral AWS release proof, which must exercise real nested KVM, enrollment,
checkpoint restore on another node, operator scale-to-zero, and forced
termination handling.

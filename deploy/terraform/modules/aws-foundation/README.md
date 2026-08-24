# AWS foundation module

Creates the shared AWS resources for one Ampule installation:

- a private, versioned, TLS-only SSE-KMS checkpoint bucket;
- a private encrypted Multi-AZ RDS PostgreSQL 17 instance with RDS-managed
  credentials, backups, deletion protection, and a final-snapshot policy;
- EKS Pod Identity roles and associations for `session-api` and the
  single-replica execution-pool operator.

The caller supplies the existing EKS cluster, VPC, private subnets, and the
security groups allowed to reach PostgreSQL. The output `operator_role_name`
is passed to each execution-pool module so it can add permissions for exactly
its own ASG.

The RDS-managed secret ARN is an integration handle, not a ready-to-mount
`DATABASE_URL`. Use the organization's secret controller to render that URL
into Kubernetes without reading the password through Terraform.

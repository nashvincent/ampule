# AWS production runbook

This runbook deploys Ampule into an existing EKS cluster with a separate
scale-to-zero EC2 execution fleet. It does not create EKS, public ingress, an
LLM gateway, or organization secret-management infrastructure.

The static package is implemented. A release is not AWS-verified until the
guarded proof at the end passes on an isolated deployment.

## 1. Verify the source tree

From the repository root:

```sh
make aws-package-check
```

Follow `.pi/skills/verify-aws-production-package/SKILL.md`. Keep Terraform
mock tests, Packer validation, an actual AMI build, and the real AWS proof as
separate evidence.

## 2. Publish immutable control-plane images

Build `session-api` and `execution-pool-operator` for the EKS node
architecture, publish them to the organization's registry, and record each
registry digest. Production Helm rendering rejects mutable tags and malformed
digests.

## 3. Build and inspect the execution-host AMI

Follow `deploy/aws/ami/README.md` with Packer 1.14.3 and Amazon plugin 1.8.2.
Use an exact source AMI ID and owner, an in-VPC build path documented there,
and a private subnet. Generate `SHA256SUMS`, the SPDX SBOM, and provenance
metadata before the build. Sign and publish them from the release pipeline.

Record the resulting AMI ID only after inspecting its Packer manifest and
installed checksums. Packer success alone does not prove nested KVM; the real
proof must execute the KVM ioctl and boot a jailed Firecracker guest.

## 4. Apply AWS infrastructure

Copy `deploy/terraform/examples/existing-eks/terraform.tfvars.example` to an
untracked secure location and provide:

- the exact EKS cluster, VPC private subnets, region, AMI, and execution
  profile revision;
- the private TLS node-API origin and CA;
- exact model-route and credential-secret maps;
- explicit TCP/443 destinations for private endpoints and model egress.

Use organization-owned encrypted Terraform state:

```sh
terraform -chdir=deploy/terraform/examples/existing-eks init
terraform -chdir=deploy/terraform/examples/existing-eks plan -out ampule.tfplan
terraform -chdir=deploy/terraform/examples/existing-eks apply ampule.tfplan
```

Confirm that the ASG has minimum and desired capacity zero before installing
the operator. Do not manually remove scale-in protection or change its fixed
termination hook.

## 5. Materialize Kubernetes configuration

Use the organization's secret operator or an equivalent audited workflow.
Ampule needs these existing objects in the target namespace:

- `ampule-database`: `database-url` for a dedicated Ampule database/schema
  owner, not the RDS master. The URL must use `sslmode=verify-full` and
  `sslrootcert=/etc/ampule/database-ca/ca.pem`.
- `ampule-rds-ca`: `ca.pem` from the current AWS RDS CA bundle.
- `ampule-node-auth`: `signing-keys.json`; no local bootstrap secret.
- `ampule-operator-auth`: `credential` shared only by the operator and the
  private operations listener.
- `ampule-node-api-tls`: `tls.crt` and `tls.key` for the private node API.
- the content-addressed model-routes ConfigMap named in Helm values.
- `ampule-aws-fleet-catalog`: `fleets.json` containing the exact Terraform
  `fleet_catalog_json` output.

Use the RDS-managed master secret only in a controlled bootstrap job to create
the narrower Ampule login and transfer ownership of the Ampule database and
schema. The runtime login must not have the RDS administration role.

## 6. Install the control plane

Export the Terraform Helm values as JSON; Helm accepts JSON values files:

```sh
terraform -chdir=deploy/terraform/examples/existing-eks \
  output -json helm_values > /secure/path/ampule-terraform-values.json
```

Install the CRD first, then the chart with an explicit context and immutable
image digests:

```sh
kubectl --context "$KUBE_CONTEXT" apply -f deploy/helm/ampule/crds/executionpools.yaml

helm --kube-context "$KUBE_CONTEXT" upgrade --install ampule deploy/helm/ampule \
  --namespace "$NAMESPACE" --create-namespace \
  -f deploy/helm/ampule/values-aws.yaml \
  -f /secure/path/ampule-terraform-values.json \
  --set sessionApi.repository="$SESSION_API_REPOSITORY" \
  --set sessionApi.digest="$SESSION_API_DIGEST" \
  --set operator.repository="$OPERATOR_REPOSITORY" \
  --set operator.digest="$OPERATOR_DIGEST" \
  --wait --timeout 10m

terraform -chdir=deploy/terraform/examples/existing-eks \
  output -raw execution_pool_manifest_yaml | \
  kubectl --context "$KUBE_CONTEXT" apply -f -
```

Set the same namespace in the command and Terraform input. Confirm
the session API has two ready replicas, the operator has one ready replica,
the node NLB is private and TLS-only, and the execution fleet still has zero
instances.

## 7. Run the destructive ephemeral proof

Use a dedicated AWS account or an explicitly isolated disposable stack. Read
`scripts/verify-aws-production.sh` before running it. Export every identity it
requires, including the exact account, region, ASG, pool, AMI, launch template
ID/version, checkpoint bucket, and Kubernetes context.

Then run:

```sh
AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances \
  ./scripts/verify-aws-production.sh
```

The proof must show zero-to-one scheduling, a real jailed microVM, an S3/KMS
checkpoint, drain to zero, cold restore on a different EC2 instance, and a
busy externally terminated host held in `Terminating:Wait` beyond 300 seconds
before safe checkpoint and replacement restore.

Record the session, attempt, checkpoint, instance, AMI, launch-template, chart
and source revisions printed or inspected during the run. Only then update
`docs/current-state.md` to mark the AWS release verified.

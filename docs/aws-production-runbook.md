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
- a stable organization-owned private DNS name for the TLS node API and its
  CA;
- an exact model-route catalog and the required empty AWS v1 credential map;
- explicit TCP/443 destinations for private endpoints and model egress.

AWS v1 deliberately rejects model-secret ARNs on the shared execution-host
instance profile. Configure the model routes for a private organization
gateway with `authentication.type: none`, and keep
`model-credential-secrets.example.json` empty. Direct/static provider keys
require the future isolated credential-delivery design in ADR 0014.

Use organization-owned encrypted Terraform state:

```sh
terraform -chdir=deploy/terraform/examples/existing-eks init
terraform -chdir=deploy/terraform/examples/existing-eks plan -out ampule.tfplan
terraform -chdir=deploy/terraform/examples/existing-eks apply ampule.tfplan
```

Confirm that the ASG has minimum and desired capacity zero before installing
the operator. Do not manually remove scale-in protection or change its fixed
termination hook.

### Stable private node API DNS

`control_plane_url` is persisted in EC2 launch-template user data. Do not set
it to the generated NLB hostname: that identity can change when the Service is
recreated. Choose an organization-owned private DNS name, such as
`node-api.ampule.internal`, before applying Terraform. Issue the
node API certificate with that DNS name in its SAN, set
`control_plane_url = "https://node-api.ampule.internal"`, and put the issuing
CA in both `node_api_ca_pem_path` and `ampule-node-api-tls`'s certificate
chain. The launch template can reference this name before its DNS record
exists: the ASG remains at zero capacity. After installing the chart in step 6,
create a private Route 53 alias to the chart's internal NLB and verify DNS/TLS
connectivity before enabling the execution pool. The NLB must remain internal
and expose only TCP/443 to the node API target port.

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
```

The chart now creates the internal NLB. Create the private DNS alias described
in step 4. Resolve the stable name and verify the certificate and HTTPS
connection from every execution subnet using an approved in-VPC diagnostic
path. Do not enable the pool or submit requests until this check passes.

Then enable reconciliation for the execution pool:

```sh
terraform -chdir=deploy/terraform/examples/existing-eks \
  output -raw execution_pool_manifest_yaml | \
  kubectl --context "$KUBE_CONTEXT" apply -f -
```

Set the same explicit namespace in the command, Terraform `namespace` input,
and the proof's `NAMESPACE` variable. Confirm
the session API has two ready replicas, the operator has one ready replica,
the node NLB is private and TLS-only, and the execution fleet still has zero
instances.

## 7. Run the destructive ephemeral proof

Use a dedicated AWS account or an explicitly isolated disposable stack. Read
`scripts/verify-aws-production.sh` before running it. Export every identity
explicitly; the proof intentionally infers none of these values:

```sh
export KUBE_CONTEXT='...'
export NAMESPACE='ampule'
export AMPULE_AWS_ACCOUNT_ID='123456789012'
export AMPULE_AWS_REGION='us-east-1'
export AMPULE_AWS_ASG='...'
export AMPULE_AWS_POOL='default'
export AMPULE_AWS_AMI_ID='ami-...'
export AMPULE_AWS_LAUNCH_TEMPLATE_ID='lt-...'
export AMPULE_AWS_LAUNCH_TEMPLATE_VERSION='1'
export AMPULE_AWS_TERMINATION_HOOK='...'
export AMPULE_AWS_ADMISSION_POLICY_REVISION='sha256:...'
export AMPULE_AWS_CHECKPOINT_BUCKET='...'
export AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN='arn:aws:kms:us-east-1:123456789012:key/...'
export AMPULE_AWS_DRAIN_DEADLINE_SECONDS='600'
export AMPULE_EXECUTION_PROFILE_REVISION='sha256:...'
export AMPULE_GUEST_KERNEL_DIGEST='sha256:...'
export AMPULE_GUEST_IMAGE_DIGEST='sha256:...'
export AMPULE_SESSION_API_IMAGE='registry.example/ampule/session-api@sha256:...'
export AMPULE_SESSION_API_REPLICAS='2'
export AMPULE_OPERATOR_IMAGE='registry.example/ampule/execution-pool-operator@sha256:...'
export AMPULE_OPERATOR_REPLICAS='1'
export AMPULE_NODE_API_ORIGIN='https://node-api.ampule.internal'
```

Use the exact Terraform outputs, AMI release manifest, and live Deployment
images to populate the values. Do not transcribe shortened digests. The drain
deadline must exceed the fixed 300-second hook timeout, and the proof's forced
request (720 seconds by default) must outlive the drain deadline by at least
120 seconds. This lets the
gate observe both operator heartbeats and the fail-safe
`Terminating:Retained` state before safe cleanup.

Then run:

```sh
AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances \
  ./scripts/verify-aws-production.sh
```

The proof must show zero-to-one scheduling in the exact pool, a real jailed
microVM with the expected guest/kernel digests, newly written S3 objects using
the exact KMS key, drain to zero, request-scoped cold-restore output on a
different EC2 instance, and a busy externally terminated host held in
`Terminating:Wait` beyond 300 seconds before it enters
`Terminating:Retained`. The operator must then terminate that retained host
only after the request and checkpoint finish, and restore the checkpoint on a
replacement.

On failure after session creation, the script pauses only the session it
created when possible, then gives the existing operator a bounded chance to
reconcile through its exact-instance fences. A failed preflight does not change
any session, operator replicas, or fleet capacity. Cleanup never issues a
generic desired-capacity decrease, because that could select another busy host.
The script preserves non-secret diagnostics in a mode-0700 directory and prints exact inspection
and emergency termination commands. Scale-in protection and retained instances
can prevent automatic cleanup. Inspect the saved ASG, lifecycle-hook,
ExecutionPool, and pod evidence before running any printed termination command.
Do not delete the diagnostics until the incident and billable capacity are
resolved.

Record the session, attempt, checkpoint, instance, AMI, launch-template, chart
and source revisions printed or inspected during the run. Only then update
`docs/current-state.md` to mark the AWS release verified.

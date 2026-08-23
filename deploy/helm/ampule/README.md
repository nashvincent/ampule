# Ampule Helm chart

This chart installs Ampule's session API and execution-pool operator into an
existing Kubernetes cluster. Execution hosts remain outside Kubernetes.

The default values are the Rancher Desktop/Lima development profile. The AWS
profile is an explicit overlay:

```sh
helm upgrade --install ampule deploy/helm/ampule \
  --namespace ampule-system --create-namespace \
  -f deploy/helm/ampule/values-aws.yaml \
  --set sessionApi.repository=REGISTRY/ampule/session-api \
  --set sessionApi.digest=sha256:... \
  --set operator.repository=REGISTRY/ampule/execution-pool-operator \
  --set operator.digest=sha256:...
```

Before installing the AWS profile, create:

- `ampule-database` with a TLS-enabled RDS `database-url`.
- `ampule-node-auth` with `signing-keys.json`.
- `ampule-operator-auth` with `credential`.
- `ampule-node-api-tls` with `tls.crt` and `tls.key`.
- `ampule-aws-fleet-catalog` with `fleets.json` from the infrastructure output.
- A content-addressed model-routes ConfigMap from the exact `routes.json`
  installed on execution hosts.

The AWS profile rejects mutable images, embedded PostgreSQL/MinIO, plaintext
node traffic, generated credentials and a single session API replica. EKS Pod
Identity associations are infrastructure resources; Kubernetes service-account
annotations are optional compatibility settings, not the primary contract.

Run `make helm-check` before committing chart changes.

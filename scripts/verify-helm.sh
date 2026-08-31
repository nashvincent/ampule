#!/bin/sh
set -eu

helm_bin=${HELM:-helm}
kube_context=${KUBE_CONTEXT:-rancher-desktop}
chart=deploy/helm/ampule
local_render=$(mktemp)
aws_render=$(mktemp)
failure_render=$(mktemp)
trap 'rm -f "$local_render" "$aws_render" "$failure_render"' EXIT HUP INT TERM

"$helm_bin" --kube-context "$kube_context" lint "$chart"
"$helm_bin" --kube-context "$kube_context" template ampule "$chart" >"$local_render"

if "$helm_bin" --kube-context "$kube_context" template ampule "$chart" \
  --set operator.replicas=2 >"$failure_render" 2>&1; then
  echo 'unsafe multi-replica operator rendered successfully' >&2
  exit 1
fi
grep -q 'requires exactly one replica' "$failure_render"

grep -q '^  name: node-api$' "$local_render"
grep -A12 '^  name: node-api$' "$local_render" | grep -q '^  type: LoadBalancer$'
grep -q '^            - name: AMPULE_NODE_BOOTSTRAP_SECRET_PATH$' "$local_render"
grep -A1 'name: AMPULE_NODE_API_ALLOW_INSECURE' "$local_render" | grep -q 'value: "true"'
grep -A1 'name: AMPULE_MAX_NATIVE_OUTPUT_BYTES_PER_REQUEST' "$local_render" | grep -q 'value: "67108864"'
grep -A1 'name: AMPULE_MAX_NATIVE_OUTPUT_EVENTS_PER_REQUEST' "$local_render" | grep -q 'value: "100000"'
grep -A1 'name: AMPULE_MAX_REQUEST_RUNTIME' "$local_render" | grep -q 'value: "1h"'
grep -q '^  name: ampule-postgres$' "$local_render"
grep -q '^  name: ampule-checkpoint-store$' "$local_render"

session_digest=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
operator_digest=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
"$helm_bin" --kube-context "$kube_context" template ampule "$chart" \
  -f "$chart/values-aws.yaml" \
  --set "sessionApi.digest=$session_digest" \
  --set "operator.digest=$operator_digest" >"$aws_render"

grep -q 'kind: PodDisruptionBudget' "$aws_render"
grep -q 'automountServiceAccountToken: true' "$aws_render"
grep -q 'REPLACE_WITH_REGISTRY/ampule/session-api@sha256:aaaaaaaa' "$aws_render"
grep -q 'REPLACE_WITH_REGISTRY/ampule/execution-pool-operator@sha256:bbbbbbbb' "$aws_render"
grep -q '^            - name: AMPULE_NODE_AWS_FLEET_CATALOG_PATH$' "$aws_render"
grep -A1 '^            - name: AMPULE_DEFAULT_EXECUTION_POOL$' "$aws_render" | grep -q 'value: "default"'
grep -q '^            - name: AMPULE_NODE_API_TLS_CERT_PATH$' "$aws_render"
grep -A1 '^            - name: AMPULE_DATABASE_REQUIRE_VERIFY_FULL$' "$aws_render" | grep -q 'value: "true"'
grep -A1 '^            - name: AMPULE_DATABASE_CA_PATH$' "$aws_render" | grep -q 'value: /etc/ampule/database-ca/ca.pem'
grep -q '^              mountPath: /etc/ampule/database-ca$' "$aws_render"
grep -q 'service.beta.kubernetes.io/aws-load-balancer-scheme: internal' "$aws_render"
grep -q '^      port: 443$' "$aws_render"

"$helm_bin" --kube-context "$kube_context" template ampule "$chart" \
  -f "$chart/values-aws.yaml" \
  --set "sessionApi.digest=$session_digest" \
  --set "operator.digest=$operator_digest" \
  --set 'sessionApi.serviceAccount.name=ampule-session-identity' \
  --set 'operator.serviceAccount.name=ampule-operator-identity' >"$failure_render"
grep -q '^  name: ampule-session-identity$' "$failure_render"
grep -q '^  name: ampule-operator-identity$' "$failure_render"
grep -q '^      serviceAccountName: ampule-session-identity$' "$failure_render"
grep -q '^      serviceAccountName: ampule-operator-identity$' "$failure_render"
if grep -q '^            - name: AMPULE_NODE_BOOTSTRAP_SECRET_PATH$' "$aws_render"; then
  echo 'AWS profile rendered the local bootstrap credential' >&2
  exit 1
fi
if grep -q '^  name: ampule-postgres$\|^  name: ampule-checkpoint-store$' "$aws_render"; then
  echo 'AWS profile rendered an embedded state service' >&2
  exit 1
fi

for override in \
  'sessionApi.digest=dev' \
  'sessionApi.replicas=1' \
  'sessionApi.defaultExecutionPool=INVALID/POOL' \
  'postgres.enabled=true' \
  'nodeApi.tls.existingSecret=' \
  'externalDatabase.ca.existingConfigMap=' \
  'modelRoutes.existingConfigMap='
do
  if "$helm_bin" --kube-context "$kube_context" template ampule "$chart" \
    -f "$chart/values-aws.yaml" \
    --set "sessionApi.digest=$session_digest" \
    --set "operator.digest=$operator_digest" \
    --set "$override" >"$failure_render" 2>&1; then
    echo "unsafe AWS Helm override rendered successfully: $override" >&2
    exit 1
  fi
done

echo 'Helm local and fail-closed AWS profiles verified'

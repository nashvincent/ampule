#!/bin/sh
set -eu

context=${1:-rancher-desktop}
namespace=${2:-ampule-system}
kubectl_bin=${3:-kubectl}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)

"$repo_root/scripts/require-local-context.sh" "$context" "$kubectl_bin"

service_type=$($kubectl_bin --context "$context" -n "$namespace" get service session-api -o jsonpath='{.spec.type}')
service_port=$($kubectl_bin --context "$context" -n "$namespace" get service session-api -o jsonpath='{.spec.ports[0].port}')
if [ "$service_type" != "LoadBalancer" ] || [ "$service_port" != "18080" ]; then
  echo "Ampule's local LoadBalancer service is not configured on port 18080" >&2
  exit 1
fi

node_service_type=$($kubectl_bin --context "$context" -n "$namespace" get service node-api -o jsonpath='{.spec.type}')
node_service_port=$($kubectl_bin --context "$context" -n "$namespace" get service node-api -o jsonpath='{.spec.ports[0].port}')
if [ "$node_service_type" != "LoadBalancer" ] || [ "$node_service_port" != "18081" ]; then
  echo "Ampule's local node LoadBalancer service is not configured on port 18081" >&2
  exit 1
fi

checkpoint_service_type=$($kubectl_bin --context "$context" -n "$namespace" get service checkpoint-store -o jsonpath='{.spec.type}')
checkpoint_service_port=$($kubectl_bin --context "$context" -n "$namespace" get service checkpoint-store -o jsonpath='{.spec.ports[0].port}')
if [ "$checkpoint_service_type" != "LoadBalancer" ] || [ "$checkpoint_service_port" != "19090" ]; then
  echo "Ampule's local checkpoint store is not configured on port 19090" >&2
  exit 1
fi

for _attempt in $(seq 1 60); do
  if curl --fail --silent --show-error --max-time 1 http://127.0.0.1:18080/healthz >/dev/null 2>&1 &&
    curl --fail --silent --show-error --max-time 1 http://127.0.0.1:18081/healthz >/dev/null 2>&1 &&
    curl --fail --silent --show-error --max-time 1 http://127.0.0.1:19090/minio/health/ready >/dev/null 2>&1; then
    echo "Rancher Desktop service gateways ready at http://127.0.0.1:18080, http://127.0.0.1:18081, and http://127.0.0.1:19090"
    exit 0
  fi
  sleep 0.25
done

echo "Rancher Desktop did not forward Ampule's public API, node API, and checkpoint LoadBalancer services to ports 18080, 18081, and 19090" >&2
echo "Enable portForwarding.includeKubernetesServices in Rancher Desktop" >&2
exit 1

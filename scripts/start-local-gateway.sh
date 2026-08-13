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

for _attempt in $(seq 1 60); do
  if curl --fail --silent --show-error --max-time 1 http://127.0.0.1:18080/healthz >/dev/null 2>&1; then
    echo "Rancher Desktop service gateway ready at http://127.0.0.1:18080"
    exit 0
  fi
  sleep 0.25
done

echo "Rancher Desktop did not forward Ampule's LoadBalancer service to port 18080" >&2
echo "Enable portForwarding.includeKubernetesServices in Rancher Desktop" >&2
exit 1

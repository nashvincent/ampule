#!/bin/sh
set -eu

context=${1:-}
kubectl_bin=${2:-kubectl}

if [ "$context" != "rancher-desktop" ]; then
  echo "refusing Kubernetes context '$context'; local development requires 'rancher-desktop'" >&2
  exit 64
fi

server=$($kubectl_bin --context "$context" config view --minify -o jsonpath='{.clusters[0].cluster.server}')

case "$server" in
  https://127.0.0.1:*|http://127.0.0.1:*|https://localhost:*|http://localhost:*) ;;
  *)
    echo "refusing non-loopback Kubernetes API server '$server'" >&2
    exit 65
    ;;
esac

echo "local Kubernetes safety check passed: $context -> $server"

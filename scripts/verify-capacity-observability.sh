#!/bin/sh
set -eu

context=${1:-${KUBE_CONTEXT:-rancher-desktop}}
namespace=${2:-${NAMESPACE:-ampule-system}}
kubectl_bin=${3:-${KUBECTL:-kubectl}}
api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
ops_url=${AMPULE_OPS_URL:-http://127.0.0.1:18082}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)

for command in curl jq "$kubectl_bin"; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done
"$repo_root/scripts/require-local-context.sh" "$context" "$kubectl_bin" >/dev/null

temporary_dir=$(mktemp -d)
port_forward_pid=
cleanup() {
	if [ -n "$port_forward_pid" ]; then
		kill "$port_forward_pid" >/dev/null 2>&1 || true
		wait "$port_forward_pid" 2>/dev/null || true
	fi
	rm -rf -- "$temporary_dir"
}
trap cleanup EXIT HUP INT TERM

if [ -z "${AMPULE_OPS_URL:-}" ]; then
	"$kubectl_bin" --context "$context" -n "$namespace" port-forward \
		service/session-api-ops 18082:8082 >"$temporary_dir/port-forward.log" 2>&1 &
	port_forward_pid=$!
	ready=false
	for _attempt in $(seq 1 40); do
		if curl -fsS --max-time 1 "$ops_url/healthz" >/dev/null 2>&1; then
			ready=true
			break
		fi
		sleep 0.25
	done
	if [ "$ready" != true ]; then
		echo "cluster-only operations endpoint did not become reachable" >&2
		cat "$temporary_dir/port-forward.log" >&2
		exit 1
	fi
fi

echo "[1/3] checking the database-backed demand contract"
curl -fsS "$api_url/readyz" >/dev/null
curl -fsS "$ops_url/internal/v1/capacity/demand" >"$temporary_dir/demand.json"
jq -e '
	(.generated_at | type == "string") and
	(.items | type == "array") and
	(all(.items[];
		(.execution_pool | type == "string" and length > 0) and
		(.execution_profile | type == "string" and length > 0) and
		(.queued_requests | type == "number" and . >= 0) and
		(.registered_slots | type == "number" and . >= 0) and
		(.immediately_eligible_slots | type == "number" and . >= 0) and
		(.attempts | keys == ["booting", "checkpointing", "provisioning", "running"]) and
		(.nodes | keys == ["busy", "draining", "offline", "ready"])
	))' "$temporary_dir/demand.json" >/dev/null

echo "[2/3] checking bounded Prometheus metrics"
curl -fsS "$ops_url/metrics" >"$temporary_dir/metrics.txt"
for metric in \
	ampule_capacity_collection_success \
	ampule_queued_requests \
	ampule_oldest_queued_request_age_seconds \
	ampule_execution_attempts \
	ampule_execution_nodes \
	ampule_registered_slots \
	ampule_immediately_eligible_slots \
	ampule_lifecycle_phase_duration_seconds \
	ampule_scheduler_iterations_total; do
	grep -Fq "$metric" "$temporary_dir/metrics.txt" || {
		echo "metrics output is missing $metric" >&2
		exit 1
	}
done
grep -Eq '^ampule_capacity_collection_success 1(\.0+)?$' "$temporary_dir/metrics.txt" || {
	echo "capacity metrics collection did not succeed" >&2
	exit 1
}
if grep -Eq '(session_id|request_id|attempt_id|checkpoint_id|node_id)=' "$temporary_dir/metrics.txt"; then
	echo "a high-cardinality product identity entered metric labels" >&2
	exit 1
fi

echo "[3/3] checking live pool/profile state and lifecycle history"
jq -e 'any(.items[]; .execution_pool == "local" and .execution_profile != "unassigned")' \
	"$temporary_dir/demand.json" >/dev/null
grep -Eq '^ampule_lifecycle_phase_duration_seconds_count\{[^}]*phase="(queue|provisioning|execution|checkpoint|request_total)"[^}]*\} [1-9][0-9]*(\.0+)?$' \
	"$temporary_dir/metrics.txt" || {
	echo "no completed lifecycle phase was exported" >&2
	exit 1
}

echo "Ampule capacity and observability verified"

#!/bin/sh
set -eu

context=${1:-${KUBE_CONTEXT:-rancher-desktop}}
namespace=${2:-${NAMESPACE:-ampule-system}}
kubectl_bin=${3:-${KUBECTL:-kubectl}}
api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
source_instance=${LIMA_INSTANCE:-firecracker-lab}
second_instance=${SECOND_LIMA_INSTANCE:-firecracker-lab-b}
source_node_id=${AMPULE_SOURCE_NODE_ID:-local-lima}
second_node_id=${AMPULE_SECOND_NODE_ID:-local-lima-b}
second_data_dir=${AMPULE_SECOND_DATA_DIR:-/var/lib/ampule-b}
unit=ampule-node-agent.service
run_token="two-node-verify-$(date +%s)-$$"
marker="AMPULE_TWO_NODE_$run_token"

for command in curl jq limactl "$kubectl_bin"; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done

repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
"$repo_root/scripts/require-local-context.sh" "$context" "$kubectl_bin" >/dev/null

psql() {
	"$kubectl_bin" --context "$context" -n "$namespace" exec postgres-0 -- \
		psql -X -qAt -F '|' -v ON_ERROR_STOP=1 -U ampule -d ampule "$@"
}

validate_id() {
	prefix=$1
	value=$2
	printf '%s\n' "$value" | grep -Eq "^${prefix}_[0-9a-f]{32}$" || {
		echo "trusted state returned an invalid $prefix identity" >&2
		exit 1
	}
}

validate_digest() {
	label=$1
	value=$2
	printf '%s\n' "$value" | grep -Eq '^sha256:[0-9a-f]{64}$' || {
		echo "trusted state returned an invalid $label digest" >&2
		exit 1
	}
}

validate_node_id() {
	value=$1
	printf '%s\n' "$value" | grep -Eq '^[a-z0-9][a-z0-9-]{0,62}$' || {
		echo "invalid local execution node ID: $value" >&2
		exit 1
	}
}

validate_node_id "$source_node_id"
validate_node_id "$second_node_id"
[ "$source_node_id" != "$second_node_id" ] || {
	echo "source and second node IDs must differ" >&2
	exit 1
}
printf '%s\n' "$second_data_dir" | grep -Eq '^/var/lib/ampule-[a-z0-9][a-z0-9-]*$' || {
	echo "second data directory must be a dedicated /var/lib/ampule-* path" >&2
	exit 1
}

file_digest_in_lima() {
	instance=$1
	path=$2
	limactl shell "$instance" -- sudo sha256sum "$path" | awk '{print "sha256:" $1}'
}

wait_for_request() {
	wait_session=$1
	wait_request=$2
	check=1
	while [ "$check" -le 180 ]; do
		state=$(curl -fsS "$api_url/v1/sessions/$wait_session/requests/$wait_request" | jq -er .state)
		case "$state" in
		completed) return 0 ;;
		cancelled|failed)
			echo "request $wait_request reached $state" >&2
			return 1
			;;
		esac
		sleep 1
		check=$((check + 1))
	done
	echo "request $wait_request did not complete" >&2
	return 1
}

wait_for_node_state() {
	node_id=$1
	wanted=$2
	check=1
	while [ "$check" -le 60 ]; do
		state=$(psql -c "SELECT COALESCE((SELECT state FROM execution_nodes WHERE id = '$node_id'), 'missing')")
		if [ "$state" = "$wanted" ]; then
			return 0
		fi
		sleep 1
		check=$((check + 1))
	done
	echo "node $node_id did not reach $wanted" >&2
	return 1
}

checkpoint_row() {
	request_id=$1
	psql -c "
		SELECT c.id, c.generation, a.id, a.node_id, a.node_incarnation_id,
		       a.execution_profile->>'revision', s.execution_profile->>'revision',
		       n.execution_profile->>'revision', n.incarnation_id,
		       COALESCE(a.restored_checkpoint_id, 'none'),
		       c.workspace_manifest_digest, c.workspace_manifest_key,
		       c.workspace_object_digest, c.workspace_object_size_bytes
		FROM requests r
		JOIN execution_attempts a ON a.id = r.attempt_id
		JOIN checkpoints c ON c.attempt_id = a.id
		JOIN agent_sessions s ON s.id = r.session_id
		JOIN execution_nodes n ON n.id = a.node_id
		WHERE r.session_id = '$session_id' AND r.id = '$request_id'
		  AND r.state = 'completed' AND a.state = 'stopped'
		  AND c.state = 'committed' AND s.latest_checkpoint_id = c.id"
}

drain_node() {
	node_id=$1
	incarnation=$2
	http_status=$(curl -sS -o /dev/null -w '%{http_code}' -X POST \
		-H "X-Ampule-Node-Incarnation: $incarnation" \
		"$api_url/internal/v1/nodes/$node_id/drain")
	[ "$http_status" = 204 ] || {
		echo "draining node $node_id returned HTTP $http_status" >&2
		return 1
	}
}

offline_node() {
	node_id=$1
	incarnation=$2
	http_status=$(curl -sS -o /dev/null -w '%{http_code}' -X POST \
		-H "X-Ampule-Node-Incarnation: $incarnation" \
		"$api_url/internal/v1/nodes/$node_id/offline")
	[ "$http_status" = 204 ] || {
		echo "taking node $node_id offline returned HTTP $http_status" >&2
		return 1
	}
}

cleanup() {
	exit_status=$?
	cleanup_failed=false
	trap - EXIT HUP INT TERM
	if limactl list --json 2>/dev/null | jq -e --arg name "$second_instance" 'select(.name == $name)' >/dev/null; then
		if limactl start "$second_instance" >/dev/null 2>&1; then
			second_incarnation=$(psql -c "SELECT COALESCE((SELECT incarnation_id FROM execution_nodes WHERE id = '$second_node_id'), '')" 2>/dev/null || true)
			if [ -n "$second_incarnation" ]; then
				drain_node "$second_node_id" "$second_incarnation" >/dev/null 2>&1 || true
			fi
			limactl shell "$second_instance" -- sudo systemctl disable --now "$unit" >/dev/null 2>&1 || true
			limactl stop "$second_instance" >/dev/null 2>&1 || true
		fi
	fi
	limactl start "$source_instance" >/dev/null 2>&1 || true
	limactl shell "$source_instance" -- sudo systemctl enable "$unit" >/dev/null 2>&1 || true
	limactl shell "$source_instance" -- sudo systemctl restart "$unit" >/dev/null 2>&1 || true
	wait_for_node_state "$source_node_id" ready >/dev/null 2>&1 || cleanup_failed=true
	if [ "$cleanup_failed" = true ]; then
		echo "node A was not restored to ready during cleanup" >&2
		exit 1
	fi
	exit "$exit_status"
}
trap cleanup EXIT HUP INT TERM

echo "[1/8] checking shared control-plane and object-store dependencies"
curl -fsS "$api_url/readyz" | jq -e '.status == "ready"' >/dev/null
curl -fsS http://127.0.0.1:19090/minio/health/ready >/dev/null
psql -c 'SELECT 1' | grep -qx 1
limactl list --json | jq -e --arg name "$source_instance" 'select(.name == $name)' >/dev/null
limactl list --json | jq -e --arg name "$second_instance" 'select(.name == $name)' >/dev/null || {
	echo "second node is not prepared; run make two-node-lab-setup" >&2
	exit 1
}

echo "[2/8] making node A the only active execution node"
limactl start "$second_instance" >/dev/null
limactl shell "$second_instance" -- sudo systemctl disable --now "$unit" >/dev/null 2>&1 || true
second_unit=$(limactl shell "$second_instance" -- systemctl cat "$unit")
printf '%s\n' "$second_unit" | grep -Fqx "Environment=AMPULE_NODE_ID=$second_node_id" || {
	echo "node B is missing its independent node identity; run make two-node-lab-setup" >&2
	exit 1
}
printf '%s\n' "$second_unit" | grep -Fqx "Environment=AMPULE_DATA_DIR=$second_data_dir" || {
	echo "node B is missing its independent data directory; run make two-node-lab-setup" >&2
	exit 1
}
limactl stop "$second_instance" >/dev/null
limactl start "$source_instance" >/dev/null
source_previous_incarnation=$(psql -c "SELECT COALESCE((SELECT incarnation_id FROM execution_nodes WHERE id = '$source_node_id'), '')")
if [ -n "$source_previous_incarnation" ]; then
	source_previous_state=$(psql -c "SELECT state FROM execution_nodes WHERE id = '$source_node_id'")
	case "$source_previous_state" in
	ready)
		drain_node "$source_node_id" "$source_previous_incarnation"
		offline_node "$source_node_id" "$source_previous_incarnation"
		;;
	draining) offline_node "$source_node_id" "$source_previous_incarnation" ;;
	offline) ;;
	*)
		echo "node A was not idle before verifier restart: $source_previous_state" >&2
		exit 1
		;;
	esac
fi
limactl shell "$source_instance" -- sudo systemctl enable "$unit" >/dev/null
limactl shell "$source_instance" -- sudo systemctl restart "$unit" >/dev/null
wait_for_node_state "$source_node_id" ready

echo "[3/8] committing a unique workspace checkpoint on node A"
session_json=$(curl -fsS -X POST "$api_url/v1/sessions" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-session" \
	--data '{"harness":"raw-process"}')
session_id=$(printf '%s' "$session_json" | jq -er .id)
validate_id ses "$session_id"
first_body=$(jq -nc --arg marker "$marker" \
	'{input:{argv:["/bin/sh","-lc",("printf %s " + ($marker|@sh) + " > /workspace/two-node-marker")],cwd:"/workspace"}}')
first_json=$(curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
	-H 'Content-Type: application/json' -H "Idempotency-Key: $run_token-request-1" --data "$first_body")
first_request=$(printf '%s' "$first_json" | jq -er .id)
validate_id req "$first_request"
wait_for_request "$session_id" "$first_request"

first_row=$(checkpoint_row "$first_request")
old_ifs=$IFS
IFS='|'
set -- $first_row
IFS=$old_ifs
[ "$#" -eq 14 ] || {
	echo "request one did not produce exactly one trusted checkpoint row" >&2
	exit 1
}
first_checkpoint=$1
first_generation=$2
first_attempt=$3
first_node=$4
first_attempt_incarnation=$5
profile_revision=$6
first_session_profile=$7
first_node_profile=$8
first_node_incarnation=$9
first_restored=${10}
first_manifest_digest=${11}
first_manifest_key=${12}
first_object_digest=${13}
first_object_size=${14}
validate_id chk "$first_checkpoint"
validate_id att "$first_attempt"
validate_digest profile "$profile_revision"
validate_digest manifest "$first_manifest_digest"
validate_digest object "$first_object_digest"
[ "$first_node" = "$source_node_id" ] && \
	[ "$first_restored" = none ] && [ "$first_generation" -gt 0 ] && [ "$first_object_size" -gt 0 ] && \
	[ "$first_attempt_incarnation" = "$first_node_incarnation" ] && \
	[ "$profile_revision" = "$first_session_profile" ] && [ "$profile_revision" = "$first_node_profile" ] || {
	echo "request one was not fenced to node A and one pinned execution profile" >&2
	exit 1
}

echo "[4/8] proving node B has no session workspace or exact checkpoint cache entry"
first_object_hex=${first_object_digest#sha256:}
[ "$first_manifest_key" = "workspace/manifests/sha256/${first_manifest_digest#sha256:}.json" ] || {
	echo "checkpoint one's manifest key is not content-addressed by its digest" >&2
	exit 1
}
second_manifest_cache="$second_data_dir/checkpoints/cache/$first_manifest_key"
second_blob_cache="$second_data_dir/checkpoints/cache/workspace/blobs/sha256/$first_object_hex.ext4.gz"
limactl start "$second_instance" >/dev/null
if limactl shell "$second_instance" -- systemctl is-active --quiet "$unit"; then
	echo "node B agent started before the cold-cache assertion" >&2
	exit 1
fi
limactl shell "$second_instance" -- test ! -e "$second_data_dir/sessions/$session_id/workspace.ext4"
limactl shell "$second_instance" -- test ! -e "$second_manifest_cache"
limactl shell "$second_instance" -- test ! -e "$second_blob_cache"

echo "[5/8] draining and stopping node A, then activating node B"
drain_node "$source_node_id" "$first_node_incarnation"
wait_for_node_state "$source_node_id" draining
limactl shell "$source_instance" -- sudo systemctl stop "$unit"
limactl stop "$source_instance" >/dev/null
limactl shell "$second_instance" -- sudo systemctl start "$unit"
wait_for_node_state "$second_node_id" ready

echo "[6/8] cold-restoring the exact checkpoint on node B"
second_body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/two-node-marker"],"cwd":"/workspace"}}'
second_json=$(curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
	-H 'Content-Type: application/json' -H "Idempotency-Key: $run_token-request-2" --data "$second_body")
second_request=$(printf '%s' "$second_json" | jq -er .id)
validate_id req "$second_request"
wait_for_request "$session_id" "$second_request"
stream_file=$(mktemp)
set +e
curl -fsS --max-time 3 "$api_url/v1/sessions/$session_id/stream?cursor=0" >"$stream_file" 2>/dev/null
stream_status=$?
set -e
case "$stream_status" in 0|28) ;; *)
	rm -f -- "$stream_file"
	echo "native replay returned an unexpected curl status: $stream_status" >&2
	exit 1
	;;
esac
stream=$(cat "$stream_file")
rm -f -- "$stream_file"
printf '%s' "$stream" | grep -Fq "$marker" || {
	echo "node B did not read the marker restored from node A" >&2
	exit 1
}

echo "[7/8] proving placement, restore identity, profile compatibility, and checkpoint advance"
second_row=$(checkpoint_row "$second_request")
old_ifs=$IFS
IFS='|'
set -- $second_row
IFS=$old_ifs
[ "$#" -eq 14 ] || {
	echo "request two did not produce exactly one trusted checkpoint row" >&2
	exit 1
}
second_checkpoint=$1
second_generation=$2
second_attempt=$3
second_node=$4
second_attempt_incarnation=$5
second_profile=$6
second_session_profile=$7
second_node_profile=$8
second_node_incarnation=$9
second_restored=${10}
validate_id chk "$second_checkpoint"
validate_id att "$second_attempt"
[ "$second_node" = "$second_node_id" ] && [ "$second_attempt" != "$first_attempt" ] && \
	[ "$second_checkpoint" != "$first_checkpoint" ] && [ "$second_generation" -gt "$first_generation" ] && \
	[ "$second_restored" = "$first_checkpoint" ] && \
	[ "$second_attempt_incarnation" = "$second_node_incarnation" ] && \
	[ "$second_profile" = "$profile_revision" ] && [ "$second_session_profile" = "$profile_revision" ] && \
	[ "$second_node_profile" = "$profile_revision" ] || {
	echo "node B did not restore the exact node-A checkpoint under the pinned execution profile" >&2
	exit 1
}
limactl shell "$second_instance" -- test -s "$second_manifest_cache"
limactl shell "$second_instance" -- test -s "$second_blob_cache"
[ "$(file_digest_in_lima "$second_instance" "$second_manifest_cache")" = "$first_manifest_digest" ] || {
	echo "node B's restored manifest does not match checkpoint one" >&2
	exit 1
}
[ "$(file_digest_in_lima "$second_instance" "$second_blob_cache")" = "$first_object_digest" ] || {
	echo "node B's restored blob does not match checkpoint one" >&2
	exit 1
}

echo "[8/8] proving node A remains absent and node B has no leaked Firecracker process"
if limactl list --json | jq -e --arg name "$source_instance" 'select(.name == $name and .status == "Running")' >/dev/null; then
	echo "node A unexpectedly restarted before cleanup" >&2
	exit 1
fi
if limactl shell "$second_instance" -- pgrep -x firecracker >/dev/null 2>&1; then
	echo "node B retained a Firecracker process" >&2
	exit 1
fi

echo "Ampule two-node cross-node restore verified"
echo "session: $session_id"
echo "nodes: $first_node, $second_node"
echo "attempts: $first_attempt, $second_attempt"
echo "checkpoints: $first_checkpoint, $second_checkpoint"

#!/bin/sh
set -eu

context=${1:-${KUBE_CONTEXT:-rancher-desktop}}
namespace=${2:-${NAMESPACE:-ampule-system}}
kubectl_bin=${3:-${KUBECTL:-kubectl}}
api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
lima_api_url=${AMPULE_LIMA_API_URL:-http://host.lima.internal:18080}
lima_instance=${LIMA_INSTANCE:-firecracker-lab}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
run_token="checkpoint-verify-$(date +%s)-$$"
marker="AMPULE_PORTABLE_$run_token"
workspace_path=
workspace_backup=
gc_filler=

for command in curl jq limactl "$kubectl_bin"; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done

"$repo_root/scripts/require-local-context.sh" "$context" "$kubectl_bin" >/dev/null

cleanup() {
	if [ -n "$workspace_path" ] && [ -n "$workspace_backup" ]; then
		limactl shell "$lima_instance" -- sudo sh -ec '
			if [ ! -e "$1" ] && [ -e "$2" ]; then
				mv -- "$2" "$1"
			fi
		' sh "$workspace_path" "$workspace_backup" >/dev/null 2>&1 || true
	fi
	if [ -n "$gc_filler" ]; then
		limactl shell "$lima_instance" -- sudo rm -f -- "$gc_filler" >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT HUP INT TERM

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

file_digest_in_lima() {
	path=$1
	limactl shell "$lima_instance" -- sudo sha256sum "$path" | awk '{print "sha256:" $1}'
}

wait_for_request() {
	wait_session=$1
	wait_request=$2
	max_checks=$3
	check=1
	while [ "$check" -le "$max_checks" ]; do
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
	echo "request $wait_request did not complete after $max_checks checks" >&2
	return 1
}

checkpoint_row_for_request() {
	request_id=$1
	psql -c "
		SELECT c.id, c.generation, c.attempt_id,
		       c.workspace_manifest_digest, c.workspace_manifest_key,
		       c.workspace_object_digest, c.workspace_object_size_bytes,
		       COALESCE(a.restored_checkpoint_id, 'none'),
		       a.execution_profile->>'revision',
		       s.execution_profile->>'revision',
		       en.execution_profile->>'revision',
		       a.node_incarnation_id,
		       en.incarnation_id
		FROM requests r
		JOIN execution_attempts a ON a.id = r.attempt_id
		JOIN checkpoints c ON c.attempt_id = a.id
		JOIN agent_sessions s ON s.id = r.session_id
		JOIN execution_nodes en ON en.id = a.node_id
		JOIN node_commands n ON n.attempt_id = a.id AND n.kind = 'checkpoint.create'
		WHERE r.session_id = '$session_id' AND r.id = '$request_id'
		  AND r.state = 'completed' AND a.state = 'stopped'
		  AND c.state = 'committed' AND s.latest_checkpoint_id = c.id
		  AND n.state = 'completed' AND r.completed_at >= c.committed_at"
}

assert_lifecycle_order() {
	attempt_id=$1
	row=$(psql -c "
		SELECT MIN(sequence) FILTER (WHERE kind = 'attempt.checkpointing'),
		       MIN(sequence) FILTER (WHERE kind = 'checkpoint.committed'),
		       MIN(sequence) FILTER (WHERE kind = 'attempt.stopped')
		FROM lifecycle_events
		WHERE session_id = '$session_id' AND attempt_id = '$attempt_id'")
	old_ifs=$IFS
	IFS='|'
	set -- $row
	IFS=$old_ifs
	[ "$#" -eq 3 ] && [ -n "$1" ] && [ "$1" -lt "$2" ] && [ "$2" -lt "$3" ] || {
		echo "checkpoint lifecycle ordering was not checkpointing < committed < stopped" >&2
		exit 1
	}
}

echo "[1/8] checking API, PostgreSQL, checkpoint store, and node configuration"
curl -fsS "$api_url/readyz" | jq -e '.status == "ready"' >/dev/null
curl -fsS http://127.0.0.1:19090/minio/health/ready >/dev/null
psql -c 'SELECT 1' | grep -qx 1
limactl shell "$lima_instance" -- systemctl is-active --quiet ampule-node-agent.service
unit=$(limactl shell "$lima_instance" -- systemctl cat ampule-node-agent.service)
for setting in \
	'Environment=AMPULE_CHECKPOINT_ENDPOINT=http://host.lima.internal:19090' \
	'Environment=AMPULE_CHECKPOINT_BUCKET=ampule-checkpoints' \
	'Environment=AMPULE_CHECKPOINT_REGION=us-east-1' \
	'Environment=AMPULE_CHECKPOINT_PATH_STYLE=true' \
	'Environment=AMPULE_CHECKPOINT_CREATE_BUCKET=true' \
	'Environment=AMPULE_CHECKPOINT_CACHE_GC_HIGH_PERCENT=85' \
	'Environment=AMPULE_CHECKPOINT_CACHE_GC_LOW_PERCENT=75' \
	'Environment=AMPULE_CHECKPOINT_CACHE_GC_MAX_BYTES=1073741824' \
	'Environment=AMPULE_CHECKPOINT_CACHE_GC_MIN_AGE=10m' \
	'Environment=AMPULE_CHECKPOINT_CACHE_GC_INTERVAL=5m' \
	'Environment=AMPULE_NODE_METRICS_ADDRESS=127.0.0.1:9091' \
	'LoadCredential=checkpoint-access-key:/etc/ampule/credentials/checkpoint-access-key' \
	'LoadCredential=checkpoint-secret-key:/etc/ampule/credentials/checkpoint-secret-key'; do
	printf '%s\n' "$unit" | grep -Fqx "$setting" || {
		echo "node-agent unit is missing checkpoint setting: $setting" >&2
		exit 1
	}
done
limactl shell "$lima_instance" -- sudo sh -ec '
	pid=$(systemctl show ampule-node-agent.service -p MainPID --value)
	case "$pid" in ""|0|*[!0-9]*) exit 1 ;; esac
	tr "\0" "\n" <"/proc/$pid/environ" | grep -Fxq "AMPULE_CHECKPOINT_BUCKET=ampule-checkpoints"
	tr "\0" "\n" <"/proc/$pid/environ" | grep -Fxq "AMPULE_CHECKPOINT_ENDPOINT=http://host.lima.internal:19090"
	tr "\0" "\n" <"/proc/$pid/environ" | grep -Fxq "AMPULE_CHECKPOINT_PATH_STYLE=true"
'

echo "[2/8] writing a unique workspace marker and waiting for its committed checkpoint"
session_json=$(curl -fsS -X POST "$api_url/v1/sessions" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-session" \
	--data '{"harness":"raw-process"}')
session_id=$(printf '%s' "$session_json" | jq -er .id)
validate_id ses "$session_id"
first_body=$(jq -nc --arg marker "$marker" \
	'{input:{argv:["/bin/sh","-lc",("printf %s " + ($marker|@sh) + " > /workspace/portable-marker; cat /workspace/portable-marker")],cwd:"/workspace"}}')
first_json=$(curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-request-1" --data "$first_body")
first_request=$(printf '%s' "$first_json" | jq -er .id)
validate_id req "$first_request"
wait_for_request "$session_id" "$first_request" 180

first_row=$(checkpoint_row_for_request "$first_request")
old_ifs=$IFS
IFS='|'
set -- $first_row
IFS=$old_ifs
[ "$#" -eq 13 ] || {
	echo "request completion was not atomically gated by one committed checkpoint" >&2
	exit 1
}
first_checkpoint=$1
first_generation=$2
first_attempt=$3
manifest_digest=$4
manifest_key=$5
object_digest=$6
object_size=$7
first_restored=$8
attempt_profile_revision=$9
session_profile_revision=${10}
node_profile_revision=${11}
attempt_incarnation=${12}
node_incarnation=${13}
validate_id chk "$first_checkpoint"
validate_id att "$first_attempt"
validate_digest manifest "$manifest_digest"
validate_digest object "$object_digest"
[ "$first_generation" -gt 0 ] && [ "$object_size" -gt 0 ] && [ "$first_restored" = none ] || {
	echo "first checkpoint metadata was not a valid initial restore point" >&2
	exit 1
}
validate_digest attempt-profile "$attempt_profile_revision"
[ "$attempt_profile_revision" = "$session_profile_revision" ] && \
	[ "$attempt_profile_revision" = "$node_profile_revision" ] || {
	echo "session, attempt, and execution node did not share one pinned execution profile" >&2
	exit 1
}
[ -n "$attempt_incarnation" ] && [ "$attempt_incarnation" = "$node_incarnation" ] || {
	echo "attempt was not fenced to the execution node incarnation that ran it" >&2
	exit 1
}
manifest_hex=${manifest_digest#sha256:}
object_hex=${object_digest#sha256:}
[ "$manifest_key" = "workspace/manifests/sha256/$manifest_hex.json" ] || {
	echo "trusted manifest key was not content-addressed by its recorded digest" >&2
	exit 1
}
object_key="workspace/blobs/sha256/$object_hex.ext4.gz"
assert_lifecycle_order "$first_attempt"

echo "[3/8] validating the exact manifest, cache blob, and mutable workspace named by trusted state"
cache_root=/var/lib/ampule/checkpoints/cache
manifest_cache="$cache_root/$manifest_key"
blob_cache="$cache_root/$object_key"
workspace_path="/var/lib/ampule/sessions/$session_id/workspace.ext4"
workspace_backup="/var/lib/ampule/sessions/$session_id/workspace.ext4.$run_token.aside"
[ "$(file_digest_in_lima "$manifest_cache")" = "$manifest_digest" ] || {
	echo "the trusted checkpoint manifest cache did not match PostgreSQL" >&2
	exit 1
}
[ "$(file_digest_in_lima "$blob_cache")" = "$object_digest" ] || {
	echo "the trusted checkpoint blob cache did not match PostgreSQL" >&2
	exit 1
}
manifest_json=$(limactl shell "$lima_instance" -- sudo cat "$manifest_cache")
printf '%s' "$manifest_json" | jq -e \
	--arg digest "$object_digest" --arg key "$object_key" --argjson size "$object_size" \
	--arg profile_revision "$attempt_profile_revision" \
	'.schema_version == 2 and
	 .media_type == "application/vnd.ampule.workspace-checkpoint.v2+json" and
	 .blob.digest == $digest and .blob.key == $key and .blob.size_bytes == $size and
	 .workspace.format == "ext4" and
	 .execution_profile.revision == $profile_revision' >/dev/null
workspace_digest=$(printf '%s' "$manifest_json" | jq -er .workspace.digest)
validate_digest workspace "$workspace_digest"
[ "$(file_digest_in_lima "$workspace_path")" = "$workspace_digest" ] || {
	echo "the mutable workspace did not match the committed manifest" >&2
	exit 1
}

echo "[4/8] moving only the validated workspace aside and corrupting only its validated cache blob"
limactl shell "$lima_instance" -- sudo test ! -e "$workspace_backup"
limactl shell "$lima_instance" -- sudo mv -- "$workspace_path" "$workspace_backup"
limactl shell "$lima_instance" -- sudo dd if=/dev/zero of="$blob_cache" bs=1 count=1 conv=notrunc status=none
[ "$(file_digest_in_lima "$blob_cache")" != "$object_digest" ] || {
	echo "the exact checkpoint cache blob was not corrupted" >&2
	exit 1
}
limactl shell "$lima_instance" -- sudo systemctl restart ampule-node-agent.service
limactl shell "$lima_instance" -- systemctl is-active --quiet ampule-node-agent.service

echo "[5/8] cold-restoring the next request from object storage on a distinct attempt"
second_body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/portable-marker"],"cwd":"/workspace"}}'
second_json=$(curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-request-2" --data "$second_body")
second_request=$(printf '%s' "$second_json" | jq -er .id)
validate_id req "$second_request"
wait_for_request "$session_id" "$second_request" 180
stream=$(curl -sS --max-time 3 "$api_url/v1/sessions/$session_id/stream?cursor=0" 2>/dev/null || true)
printf '%s' "$stream" | grep -Fq "$marker" || {
	echo "the replacement attempt did not read the cold-restored workspace marker" >&2
	exit 1
}
[ "$(file_digest_in_lima "$blob_cache")" = "$object_digest" ] || {
	echo "the corrupted cache blob was not repaired from object storage before restore" >&2
	exit 1
}

echo "[6/8] proving restore identity, advancing checkpoints, and lifecycle ordering"
second_row=$(checkpoint_row_for_request "$second_request")
old_ifs=$IFS
IFS='|'
set -- $second_row
IFS=$old_ifs
[ "$#" -eq 13 ] || {
	echo "second request completion was not atomically gated by one committed checkpoint" >&2
	exit 1
}
second_checkpoint=$1
second_generation=$2
second_attempt=$3
second_restored=$8
second_attempt_profile_revision=$9
second_session_profile_revision=${10}
second_node_profile_revision=${11}
second_attempt_incarnation=${12}
second_node_incarnation=${13}
validate_id chk "$second_checkpoint"
validate_id att "$second_attempt"
[ "$second_attempt" != "$first_attempt" ] && \
	[ "$second_checkpoint" != "$first_checkpoint" ] && \
	[ "$second_generation" -gt "$first_generation" ] && \
	[ "$second_restored" = "$first_checkpoint" ] && \
	[ "$second_attempt_profile_revision" = "$attempt_profile_revision" ] && \
	[ "$second_session_profile_revision" = "$attempt_profile_revision" ] && \
	[ "$second_node_profile_revision" = "$attempt_profile_revision" ] && \
	[ -n "$second_attempt_incarnation" ] && \
	[ "$second_attempt_incarnation" = "$second_node_incarnation" ] || {
	echo "the next attempt did not restore the exact prior checkpoint and advance it" >&2
	exit 1
}
assert_lifecycle_order "$second_attempt"
node_metrics=$(limactl shell "$lima_instance" -- curl -fsS http://127.0.0.1:9091/metrics)
printf '%s\n' "$node_metrics" | grep -Eq '^ampule_node_checkpoint_operation_duration_seconds_count\{operation="restore",outcome="success"\} [1-9][0-9]*(\.0+)?$' || {
	echo "node metrics did not record the successful cold restore" >&2
	exit 1
}
printf '%s\n' "$node_metrics" | grep -Eq '^ampule_node_checkpoint_cache_access_total\{artifact="blob",outcome="repair"\} [1-9][0-9]*(\.0+)?$' || {
	echo "node metrics did not record corrupt-cache repair" >&2
	exit 1
}
if printf '%s\n' "$node_metrics" | grep -Eq '(session_id|request_id|attempt_id|checkpoint_id|node_id)='; then
	echo "a high-cardinality identity entered node metrics" >&2
	exit 1
fi

echo "[7/8] proving checkpoint credentials did not cross into execution data"
# Keep credential values wholly inside the trusted execution host. They are
# never copied into this verifier's arguments, environment, output, or files.
limactl shell "$lima_instance" -- sudo sh -ec '
	pid=$(systemctl show ampule-node-agent.service -p MainPID --value)
	case "$pid" in ""|0|*[!0-9]*) exit 1 ;; esac
	stream_file=$(mktemp)
	unit_file=$(mktemp)
	journal_file=$(mktemp)
	trap '\''rm -f "$stream_file" "$unit_file" "$journal_file"'\'' EXIT HUP INT TERM
	set +e
	curl -fsS --max-time 3 "$2/v1/sessions/$1/stream?cursor=0" >"$stream_file" 2>/dev/null
	curl_status=$?
	set -e
	case "$curl_status" in 0|28) ;; *) exit "$curl_status" ;; esac
	grep -q "^event:" "$stream_file"
	systemctl cat ampule-node-agent.service >"$unit_file"
	journalctl -u ampule-node-agent.service --no-pager >"$journal_file"
	assert_absent_file() {
		pattern_file=$1
		target_file=$2
		message=$3
		if grep -aFq -f "$pattern_file" "$target_file"; then
			echo "$message" >&2
			exit 1
		else
			status=$?
			[ "$status" -eq 1 ] || exit "$status"
		fi
	}
	for credential_file in /etc/ampule/credentials/checkpoint-access-key /etc/ampule/credentials/checkpoint-secret-key; do
		test -s "$credential_file"
		assert_absent_file "$credential_file" "/proc/$pid/environ" "a checkpoint credential entered the node-agent environment"
		if grep -aFRq -f "$credential_file" /var/lib/ampule; then
			echo "a checkpoint credential entered execution data" >&2
			exit 1
		else
			scan_status=$?
			[ "$scan_status" -eq 1 ] || exit "$scan_status"
		fi
		assert_absent_file "$credential_file" "$unit_file" "a checkpoint credential entered the node-agent unit"
		assert_absent_file "$credential_file" "$journal_file" "a checkpoint credential entered node-agent logs"
		assert_absent_file "$credential_file" "$stream_file" "a checkpoint credential entered native replay"
	done
' sh "$session_id" "$lima_api_url"

echo "[8/8] forcing startup cache GC above the absolute cap"
gc_filler="$cache_root/workspace/blobs/sha256/ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff.ext4.gz"
limactl shell "$lima_instance" -- sudo sh -ec '
	test ! -e "$1"
	install -d -m 0750 "$(dirname "$1")"
	truncate -s 1073741825 "$1"
	touch -d "1970-01-02 UTC" "$1"
	chmod 0440 "$1"
' sh "$gc_filler"
limactl shell "$lima_instance" -- sudo systemctl restart ampule-node-agent.service
check=1
while [ "$check" -le 30 ]; do
	if limactl shell "$lima_instance" -- sudo test ! -e "$gc_filler"; then
		break
	fi
	sleep 1
	check=$((check + 1))
done
[ "$check" -le 30 ] || {
	echo "startup cache GC did not remove the old over-cap cache object" >&2
	exit 1
}
check=1
while [ "$check" -le 30 ]; do
	node_state=$(psql -c "SELECT state FROM execution_nodes WHERE id = 'local-lima'")
	[ "$node_state" = ready ] && break
	sleep 1
	check=$((check + 1))
done
[ "$node_state" = ready ] || {
	echo "execution node did not register ready after startup cache GC" >&2
	exit 1
}
limactl shell "$lima_instance" -- sudo test -f "$workspace_path"
node_metrics=$(limactl shell "$lima_instance" -- curl -fsS http://127.0.0.1:9091/metrics)
printf '%s\n' "$node_metrics" | grep -Eq '^ampule_node_checkpoint_cache_gc_runs_total\{outcome="success",trigger="startup"\} 1(\.0+)?$' || {
	echo "node metrics did not record successful startup cache GC" >&2
	exit 1
}
printf '%s\n' "$node_metrics" | grep -Eq '^ampule_node_checkpoint_cache_gc_deleted_bytes_total [1-9][0-9]*(\.[0-9]+)?([eE][+-]?[0-9]+)?$' || {
	echo "node metrics did not record cache eviction bytes" >&2
	exit 1
}
printf '%s\n' "$node_metrics" | grep -Eq '^ampule_node_checkpoint_cache_gc_deleted_files_total 1(\.0+)?$' || {
	echo "startup cache GC removed an unexpected number of cache files" >&2
	exit 1
}

if limactl shell "$lima_instance" -- pgrep -x firecracker >/dev/null 2>&1; then
	echo "a Firecracker process remained after checkpoint verification" >&2
	exit 1
fi
limactl shell "$lima_instance" -- sudo rm -f -- "$workspace_backup"
workspace_backup=

echo "Ampule portable checkpoints verified"
echo "session: $session_id"
echo "attempts: $first_attempt, $second_attempt"
echo "checkpoints: $first_checkpoint, $second_checkpoint"

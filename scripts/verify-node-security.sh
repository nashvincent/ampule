#!/bin/sh
set -eu

context=${1:-${KUBE_CONTEXT:-rancher-desktop}}
namespace=${2:-${NAMESPACE:-ampule-system}}
kubectl_bin=${3:-${KUBECTL:-kubectl}}
public_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
node_url=${AMPULE_NODE_API_URL:-http://127.0.0.1:18081}
lima_instance=${LIMA_INSTANCE:-firecracker-lab}
node_id=${AMPULE_NODE_ID:-local-lima}
unit=${AMPULE_NODE_SYSTEMD_UNIT:-ampule-node-agent.service}
credential_name=${AMPULE_NODE_BOOTSTRAP_CREDENTIAL_NAME:-node-bootstrap}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)

for command in curl grep jq limactl go "$kubectl_bin"; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done
printf '%s\n' "$credential_name" | grep -Eq '^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$' || {
	echo "invalid systemd credential name" >&2
	exit 1
}
"$repo_root/scripts/require-local-context.sh" "$context" "$kubectl_bin" >/dev/null

temporary_dir=$(mktemp -d)
cleanup() { rm -rf -- "$temporary_dir"; }
trap cleanup EXIT HUP INT TERM

psql() {
	"$kubectl_bin" --context "$context" -n "$namespace" exec postgres-0 -- \
		psql -X -qAt -F '|' -v ON_ERROR_STOP=1 -U ampule -d ampule "$@"
}

expect_status() {
	expected=$1
	label=$2
	shift 2
	status=$(curl -sS --max-time 5 -o "$temporary_dir/response" -w '%{http_code}' "$@" || true)
	[ "$status" = "$expected" ] || {
		echo "$label returned HTTP $status; expected $expected" >&2
		exit 1
	}
}

contains_ampule_token() {
	grep -aEq 'amp1\.[A-Za-z0-9_-]{1,64}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+' "$1"
}

protocol_header='X-Ampule-Node-Protocol-Version: 1'
incarnation_header='X-Ampule-Node-Incarnation: verifier-incarnation'
forged_access='amp1.forged.cGF5bG9hZA.c2lnbmF0dXJl'
enrollment_body='{"node_id":"verifier-node","incarnation_id":"verifier-incarnation","pool":"local","attestation":{"type":"local-psk"}}'

echo "[1/5] checking that public and private routes do not overlap"
curl -fsS "$public_url/readyz" | jq -e '.status == "ready"' >/dev/null
expect_status 404 "public enrollment route" -X POST \
	-H "$protocol_header" -H "$incarnation_header" -H 'Content-Type: application/json' \
	--data "$enrollment_body" "$public_url/internal/v1/nodes/enroll"
expect_status 404 "public node mutation route" -X POST \
	-H "$protocol_header" -H "$incarnation_header" \
	"$public_url/internal/v1/nodes/verifier-node/heartbeat"
expect_status 404 "public metrics route" "$public_url/metrics"
expect_status 404 "private operations route" "$node_url/internal/v1/capacity/demand"
expect_status 404 "private public-session route" \
	"$node_url/v1/sessions/verifier-session"

echo "[2/5] checking fail-closed enrollment and node authorization"
expect_status 401 "enrollment without a bootstrap credential" -X POST \
	-H "$protocol_header" -H "$incarnation_header" -H 'Content-Type: application/json' \
	--data "$enrollment_body" "$node_url/internal/v1/nodes/enroll"
expect_status 401 "enrollment with a forged bootstrap credential" -X POST \
	-H "$protocol_header" -H "$incarnation_header" -H 'Content-Type: application/json' \
	-H 'Authorization: Ampule-Bootstrap verifier-forged-bootstrap-credential' \
	--data "$enrollment_body" "$node_url/internal/v1/nodes/enroll"
if grep -Fq 'verifier-forged-bootstrap-credential' "$temporary_dir/response"; then
	echo "an enrollment failure reflected credential material" >&2
	exit 1
fi
expect_status 401 "node mutation without an access credential" -X POST \
	-H "$protocol_header" -H "$incarnation_header" \
	"$node_url/internal/v1/nodes/verifier-node/heartbeat"
expect_status 401 "node mutation with a forged access credential" -X POST \
	-H "$protocol_header" -H "$incarnation_header" \
	-H "Authorization: Bearer $forged_access" \
	"$node_url/internal/v1/nodes/verifier-node/heartbeat"
if grep -Fq "$forged_access" "$temporary_dir/response"; then
	echo "an authorization failure reflected credential material" >&2
	exit 1
fi

echo "[3/5] running explicit signing-key rotation evidence"
(
	cd "$repo_root"
	go test ./internal/nodeauth -run '^TestSigningKeyRotation$' -count=1 -v
) >"$temporary_dir/rotation-tests.txt"
grep -Fq -- '--- PASS: TestSigningKeyRotation' "$temporary_dir/rotation-tests.txt" || {
	echo "required signing-key rotation evidence did not execute" >&2
	exit 1
}

echo "[4/5] restarting one idle Lima node and proving authenticated registration"
limactl list --json | jq -e --arg name "$lima_instance" 'select(.name == $name)' >/dev/null || {
	echo "Lima instance $lima_instance is not prepared" >&2
	exit 1
}
limactl start "$lima_instance" >/dev/null
unit_definition=$(limactl shell "$lima_instance" -- systemctl cat "$unit")
printf '%s\n' "$unit_definition" | grep -Fq \
	'Environment=AMPULE_CONTROL_PLANE_URL=http://host.lima.internal:18081' || {
	echo "the local node does not target the private node listener" >&2
	exit 1
}
credential_source=$(printf '%s\n' "$unit_definition" |
	sed -n "s|^LoadCredential=${credential_name}:||p" | tail -n 1)
case "$credential_source" in
/etc/ampule/credentials/*) ;;
*)
	echo "the local node does not load its bootstrap PSK as a dedicated systemd credential" >&2
	exit 1
	;;
esac
bootstrap_secret=$(limactl shell "$lima_instance" -- sudo cat "$credential_source")
[ "${#bootstrap_secret}" -ge 32 ] || {
	echo "the local bootstrap credential is missing or too short" >&2
	exit 1
}
if printf '%s\n' "$unit_definition" | grep -Fq "$bootstrap_secret"; then
	echo "the systemd unit inlines the bootstrap credential" >&2
	exit 1
fi
if printf '%s\n' "$unit_definition" | grep -Eq '^Environment=.*(ACCESS_TOKEN|BOOTSTRAP_SECRET|BOOTSTRAP_CREDENTIAL)='; then
	echo "the systemd unit injects a node secret as an environment value" >&2
	exit 1
fi
if printf '%s\n' "$unit_definition" >"$temporary_dir/unit.txt" && contains_ampule_token "$temporary_dir/unit.txt"; then
	echo "the systemd unit contains an Ampule access token" >&2
	exit 1
fi

before=$(psql -c "
	SELECT COALESCE((SELECT incarnation_id FROM execution_nodes WHERE id = '$node_id'), ''),
	       COALESCE((SELECT state FROM execution_nodes WHERE id = '$node_id'), 'missing'),
	       COALESCE((SELECT active_attempt_id FROM execution_nodes WHERE id = '$node_id'), '')")
old_ifs=$IFS
IFS='|'
set -- $before
IFS=$old_ifs
before_incarnation=${1:-}
before_state=${2:-missing}
before_attempt=${3:-}
[ -z "$before_attempt" ] || {
	echo "node $node_id owns active attempt $before_attempt; refusing to restart it" >&2
	exit 1
}
case "$before_state" in ready|draining|offline|missing) ;; *)
	echo "node $node_id is in unexpected state $before_state" >&2
	exit 1
;; esac

log_since=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
limactl shell "$lima_instance" -- sudo systemctl restart "$unit"
check=1
while [ "$check" -le 60 ]; do
	current=$(psql -c "
		SELECT COALESCE((SELECT incarnation_id FROM execution_nodes WHERE id = '$node_id'), ''),
		       COALESCE((SELECT state FROM execution_nodes WHERE id = '$node_id'), 'missing'),
		       COALESCE((SELECT pool FROM execution_nodes WHERE id = '$node_id'), '')")
	old_ifs=$IFS
	IFS='|'
	set -- $current
	IFS=$old_ifs
	current_incarnation=${1:-}
	current_state=${2:-missing}
	current_pool=${3:-}
	if [ -n "$current_incarnation" ] && [ "$current_incarnation" != "$before_incarnation" ] && \
		[ "$current_state" = ready ] && [ "$current_pool" = local ] && \
		limactl shell "$lima_instance" -- systemctl is-active --quiet "$unit"; then
		break
	fi
	sleep 1
	check=$((check + 1))
done
if [ "$check" -gt 60 ]; then
	echo "the restarted node did not enroll and register a new ready incarnation" >&2
	limactl shell "$lima_instance" -- systemctl --no-pager --full status "$unit" >&2 || true
	limactl shell "$lima_instance" -- \
		journalctl -u "$unit" --since "$log_since" --no-pager -n 80 >&2 || true
	exit 1
fi

echo "[5/5] checking that node credentials did not cross disclosure boundaries"
limactl shell "$lima_instance" -- systemctl show "$unit" -p Environment --value \
	>"$temporary_dir/node-environment.txt"
limactl shell "$lima_instance" -- \
	journalctl -u "$unit" --since "$log_since" --no-pager \
	>"$temporary_dir/node-logs.txt"
"$kubectl_bin" --context "$context" -n "$namespace" logs deployment/session-api \
	--all-containers=true --since=10m >"$temporary_dir/control-plane-logs.txt"
for candidate in \
	"$temporary_dir/node-environment.txt" \
	"$temporary_dir/node-logs.txt" \
	"$temporary_dir/control-plane-logs.txt"; do
	if grep -Fq "$bootstrap_secret" "$candidate"; then
		echo "the bootstrap credential crossed an environment or log boundary" >&2
		exit 1
	fi
	if contains_ampule_token "$candidate"; then
		echo "an Ampule node access token crossed an environment or log boundary" >&2
		exit 1
	fi
done

if ! limactl shell "$lima_instance" -- sudo sh -c '
	credential_path=$1
	secret=$(cat "$credential_path")
	shift
	for root in /var/lib/ampule/attempts /var/lib/ampule/sessions; do
		[ ! -e "$root" ] || set -- "$@" "$root"
	done
	[ "$#" -gt 0 ] || exit 0
	if find "$@" -type f -exec grep -a -F -q -- "$secret" {} \; -print -quit | grep -q .; then
		exit 31
	fi
	if find "$@" -type f -exec grep -a -E -q -- \
		"amp1\\.[A-Za-z0-9_-]{1,64}\\.[A-Za-z0-9_-]+\\.[A-Za-z0-9_-]+" {} \; -print -quit | grep -q .; then
		exit 32
	fi
' verifier "$credential_source"; then
	echo "a node credential was found in guest, attempt, or workspace files" >&2
	exit 1
fi

echo "Ampule node control-plane security verified"

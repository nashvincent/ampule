#!/bin/sh
set -eu

# This is Ampule's destructive, billable release gate. It operates only on an
# already-deployed ephemeral AWS stack and refuses to infer its target.
confirmation=${AMPULE_AWS_PROOF_CONFIRM:-}
[ "$confirmation" = "terminate-ephemeral-ampule-instances" ] || {
	echo 'set AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances' >&2
	exit 1
}

required_env='AMPULE_AWS_ACCOUNT_ID AMPULE_AWS_REGION AMPULE_AWS_ASG AMPULE_AWS_POOL AMPULE_AWS_AMI_ID AMPULE_AWS_LAUNCH_TEMPLATE_ID AMPULE_AWS_LAUNCH_TEMPLATE_VERSION AMPULE_AWS_CHECKPOINT_BUCKET KUBE_CONTEXT'
for name in $required_env; do
	eval "value=\${$name:-}"
	[ -n "$value" ] || { echo "missing required environment: $name" >&2; exit 1; }
done

namespace=${NAMESPACE:-ampule-system}
kubectl_bin=${KUBECTL:-kubectl}
aws_bin=${AWS:-aws}
api_origin=${AMPULE_API_ORIGIN:-http://127.0.0.1:18080}
ops_origin=${AMPULE_OPS_ORIGIN:-http://127.0.0.1:18082}
proof_timeout=${AMPULE_AWS_PROOF_TIMEOUT_SECONDS:-1800}
forced_hold=${AMPULE_AWS_FORCED_HOLD_SECONDS:-360}

case "$proof_timeout:$forced_hold" in
	*[!0-9:]*|:*|*:) echo 'proof timeouts must be positive integers' >&2; exit 1 ;;
esac
[ "$proof_timeout" -ge 900 ] || { echo 'proof timeout must be at least 900 seconds' >&2; exit 1; }
[ "$forced_hold" -gt 300 ] || { echo 'forced hold must exceed the 300-second lifecycle-hook timeout' >&2; exit 1; }

for command in curl jq base64 "$kubectl_bin" "$aws_bin"; do
	command -v "$command" >/dev/null 2>&1 || { echo "missing required command: $command" >&2; exit 1; }
done

printf '%s\n' "$AMPULE_AWS_ACCOUNT_ID" | grep -Eq '^[0-9]{12}$' || { echo 'invalid AWS account ID' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_REGION" | grep -Eq '^[a-z]{2}-[a-z]+-[0-9]+$' || { echo 'invalid AWS region' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_ASG" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9_.:/=+@-]{0,254}$' || { echo 'invalid ASG name' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_POOL" | grep -Eq '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$' || { echo 'invalid pool name' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_AMI_ID" | grep -Eq '^ami-[0-9a-f]{8,17}$' || { echo 'invalid AMI ID' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" | grep -Eq '^lt-[0-9a-f]{8,17}$' || { echo 'invalid launch-template ID' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" | grep -Eq '^[1-9][0-9]*$' || { echo 'invalid launch-template version' >&2; exit 1; }

caller_account=$($aws_bin sts get-caller-identity --region "$AMPULE_AWS_REGION" --query Account --output text)
[ "$caller_account" = "$AMPULE_AWS_ACCOUNT_ID" ] || {
	echo "AWS caller account $caller_account does not match the approved account" >&2
	exit 1
}

cluster_name=$($kubectl_bin --context "$KUBE_CONTEXT" config view --minify -o jsonpath='{.clusters[0].name}')
[ -n "$cluster_name" ] || { echo 'explicit Kubernetes context has no cluster' >&2; exit 1; }

temporary_dir=$(mktemp -d)
api_forward_pid=
ops_forward_pid=
cleanup() {
	status=$?
	trap - EXIT HUP INT TERM
	for pid in "$api_forward_pid" "$ops_forward_pid"; do
		[ -z "$pid" ] || kill "$pid" >/dev/null 2>&1 || true
		[ -z "$pid" ] || wait "$pid" 2>/dev/null || true
	done
	rm -rf -- "$temporary_dir"
	if [ "$status" -ne 0 ]; then
		echo "AWS proof stopped; inspect exact ASG $AMPULE_AWS_ASG before cleanup" >&2
	fi
	exit "$status"
}
trap cleanup EXIT HUP INT TERM

$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" port-forward service/session-api 18080:8080 >"$temporary_dir/api-forward.log" 2>&1 &
api_forward_pid=$!
$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" port-forward service/session-api-ops 18082:8082 >"$temporary_dir/ops-forward.log" 2>&1 &
ops_forward_pid=$!

deadline=$(( $(date +%s) + 60 ))
while ! curl -fsS --max-time 1 "$api_origin/readyz" >/dev/null 2>&1 || ! curl -fsS --max-time 1 "$ops_origin/healthz" >/dev/null 2>&1; do
	[ "$(date +%s)" -lt "$deadline" ] || { cat "$temporary_dir"/*-forward.log >&2; exit 1; }
	sleep 1
done

operator_credential=$($kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get secret ampule-operator-auth -o jsonpath='{.data.credential}' | base64 -d)
[ -n "$operator_credential" ] || { echo 'operator credential is empty' >&2; exit 1; }
operator_auth="Authorization: Ampule-Operator $operator_credential"

asg_json() {
	$aws_bin autoscaling describe-auto-scaling-groups --region "$AMPULE_AWS_REGION" \
		--auto-scaling-group-names "$AMPULE_AWS_ASG" --output json
}

inventory() {
	curl -fsS -H "$operator_auth" "$ops_origin/internal/v1/capacity/nodes?execution_pool=$AMPULE_AWS_POOL"
}

wait_until() {
	label=$1
	shift
	end=$(( $(date +%s) + proof_timeout ))
	while ! "$@"; do
		[ "$(date +%s)" -lt "$end" ] || { echo "timed out waiting for $label" >&2; return 1; }
		sleep 2
	done
}

asg_desired_is() {
	asg_json | jq -e --argjson desired "$1" '.AutoScalingGroups[0].DesiredCapacity == $desired' >/dev/null
}

instance_absent() {
	! asg_json | jq -e --arg id "$1" '.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id)' >/dev/null
}

instance_lifecycle_is() {
	asg_json | jq -e --arg id "$1" --arg lifecycle "$2" \
		'.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id and .LifecycleState == $lifecycle)' >/dev/null
}

ready_node_count_is() {
	inventory | jq -e --argjson wanted "$1" '[.items[] | select(.state == "ready")] | length == $wanted' >/dev/null
}

node_is_busy() {
	inventory | jq -e --arg id "$1" '.items[] | select(.node_id == $id and .active == true)' >/dev/null
}

fleet_is_empty() {
	asg_json | jq -e '[.AutoScalingGroups[0].Instances[] | select(.LifecycleState != "Terminated")] | length == 0' >/dev/null
}

wait_request() {
	session=$1 request=$2 wanted=${3:-completed}
	end=$(( $(date +%s) + proof_timeout ))
	while :; do
		state=$(curl -fsS "$api_origin/v1/sessions/$session/requests/$request" | jq -er .state)
		[ "$state" = "$wanted" ] && return 0
		case "$state" in failed|cancelled) echo "request $request reached $state" >&2; return 1 ;; esac
		[ "$(date +%s)" -lt "$end" ] || { echo "request $request did not reach $wanted" >&2; return 1; }
		sleep 2
	done
}

request_attempt() {
	curl -fsS "$api_origin/v1/sessions/$1/requests/$2" | jq -er .attempt_id
}

node_for_attempt() {
	_attempt=$1
	# One customer session occupies one VM and each node has one slot. During
	# this serial proof, the only active/busy node owns the running attempt.
	inventory | jq -er '.items[] | select(.state == "busy" or .state == "ready") | .node_id' | head -n 1
}

instance_from_node() {
	printf '%s\n' "$1" | awk -F/ '{print $NF}' | grep -E '^i-[0-9a-f]{8,17}$'
}

assert_instance_identity() {
	instance=$1
	$aws_bin ec2 describe-instances --region "$AMPULE_AWS_REGION" --instance-ids "$instance" --output json | jq -e \
		--arg ami "$AMPULE_AWS_AMI_ID" --arg lt "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" --arg ltv "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" '
		.Reservations | length == 1 and .[0].Instances | length == 1 and
		.[0].ImageId == $ami and .[0].LaunchTemplate.LaunchTemplateId == $lt and
		(.[0].LaunchTemplate.Version|tostring) == $ltv and
		.[0].PublicIpAddress == null and .[0].State.Name == "running"' >/dev/null
}

create_request() {
	session=$1 key=$2 body=$3
	curl -fsS -X POST "$api_origin/v1/sessions/$session/requests" \
		-H 'Content-Type: application/json' -H "Idempotency-Key: $key" --data "$body" | jq -er .id
}

stream_contains() {
	session=$1 marker=$2 output=$temporary_dir/stream
	set +e
	curl -fsS --max-time 5 "$api_origin/v1/sessions/$session/stream?cursor=0" >"$output"
	status=$?
	set -e
	case "$status" in 0|28) ;; *) return "$status" ;; esac
	grep -Fq "$marker" "$output"
}

echo '[1/9] proving fail-closed production deployment and empty fleet'
$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get deployment session-api -o json | jq -e '
	([.spec.template.spec.containers[0].env[].name] | contains(["AMPULE_NODE_AWS_FLEET_CATALOG_PATH","AMPULE_NODE_API_TLS_CERT_PATH","AMPULE_NODE_API_TLS_KEY_PATH"])) and
	([.spec.template.spec.containers[0].env[].name] | contains(["AMPULE_NODE_BOOTSTRAP_SECRET_PATH"]) | not)' >/dev/null
asg_json >"$temporary_dir/asg.json"
jq -e '.AutoScalingGroups | length == 1 and .[0].DesiredCapacity == 0 and ([.[0].Instances[] | select(.LifecycleState != "Terminated")] | length == 0)' "$temporary_dir/asg.json" >/dev/null

run_id="aws-proof-$(date +%s)-$$"
marker="AMPULE_AWS_COLD_$run_id"
forced_marker="AMPULE_AWS_FORCED_$run_id"

echo '[2/9] scaling zero to one and committing an S3/KMS workspace checkpoint'
session=$(curl -fsS -X POST "$api_origin/v1/sessions" -H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_id-session" --data '{"harness":"raw-process"}' | jq -er .id)
body=$(jq -nc --arg marker "$marker" '{input:{argv:["/bin/sh","-lc",("printf %s " + ($marker|@sh) + " > /workspace/aws-marker")],cwd:"/workspace"}}')
request1=$(create_request "$session" "$run_id-request-1" "$body")
wait_request "$session" "$request1"
checkpoint1=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
attempt1=$(request_attempt "$session" "$request1")
wait_until 'first registered execution node' ready_node_count_is 1
node1=$(node_for_attempt "$attempt1")
instance1=$(instance_from_node "$node1")
assert_instance_identity "$instance1"

echo '[3/9] draining to zero through the lifecycle hook'
wait_until 'ASG desired capacity zero' asg_desired_is 0
wait_until 'first instance termination' instance_absent "$instance1"

echo '[4/9] cold-restoring on a distinct EC2 host'
body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/aws-marker"],"cwd":"/workspace"}}'
request2=$(create_request "$session" "$run_id-request-2" "$body")
wait_request "$session" "$request2"
checkpoint2=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
[ "$checkpoint2" != "$checkpoint1" ] || { echo 'checkpoint did not advance after cold restore' >&2; exit 1; }
stream_contains "$session" "$marker" || { echo 'cold-restored marker missing from native stream' >&2; exit 1; }
wait_until 'second registered execution node' ready_node_count_is 1
node2=$(node_for_attempt "$(request_attempt "$session" "$request2")")
instance2=$(instance_from_node "$node2")
[ "$instance2" != "$instance1" ] || { echo 'cold restore reused the terminated EC2 instance' >&2; exit 1; }
assert_instance_identity "$instance2"

echo '[5/9] starting work that outlives the termination-hook timeout'
body=$(jq -nc --arg marker "$forced_marker" --arg seconds "$forced_hold" \
	'{input:{argv:["/bin/sh","-lc",("printf %s " + ($marker|@sh) + " > /workspace/forced-marker; sleep " + $seconds + "; cat /workspace/forced-marker")],cwd:"/workspace"}}')
request3=$(create_request "$session" "$run_id-request-3" "$body")
wait_request "$session" "$request3" running
wait_until 'busy second node' node_is_busy "$node2"

echo '[6/9] forcing exact external ASG termination and proving heartbeats'
$aws_bin autoscaling terminate-instance-in-auto-scaling-group --region "$AMPULE_AWS_REGION" \
	--instance-id "$instance2" --no-should-decrement-desired-capacity >/dev/null
wait_until 'Terminating:Wait lifecycle' instance_lifecycle_is "$instance2" 'Terminating:Wait'
sleep 305
asg_json | jq -e --arg id "$instance2" '.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id and .LifecycleState == "Terminating:Wait")' >/dev/null || {
	echo 'busy instance did not remain in Terminating:Wait beyond the hook timeout; lifecycle heartbeat proof failed' >&2
	exit 1
}
wait_request "$session" "$request3"
checkpoint3=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
[ "$checkpoint3" != "$checkpoint2" ] || { echo 'forced-drain request did not commit a checkpoint' >&2; exit 1; }
wait_until 'forced instance termination' instance_absent "$instance2"

echo '[7/9] restoring the forced-drain checkpoint on its replacement'
body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/forced-marker"],"cwd":"/workspace"}}'
request4=$(create_request "$session" "$run_id-request-4" "$body")
wait_request "$session" "$request4"
stream_contains "$session" "$forced_marker" || { echo 'forced-drain marker missing after replacement restore' >&2; exit 1; }
node3=$(node_for_attempt "$(request_attempt "$session" "$request4")")
instance3=$(instance_from_node "$node3")
[ "$instance3" != "$instance2" ] || { echo 'forced termination did not move work to a replacement host' >&2; exit 1; }
assert_instance_identity "$instance3"

echo '[8/9] verifying checkpoint-bucket encryption and final scale-to-zero'
$aws_bin s3api get-bucket-encryption --region "$AMPULE_AWS_REGION" --bucket "$AMPULE_AWS_CHECKPOINT_BUCKET" --output json | \
	jq -e '.ServerSideEncryptionConfiguration.Rules[] | select(.ApplyServerSideEncryptionByDefault.SSEAlgorithm == "aws:kms")' >/dev/null
wait_until 'final ASG desired capacity zero' asg_desired_is 0
wait_until 'final execution fleet empty' fleet_is_empty

echo '[9/9] AWS production proof passed'
echo "session: $session"
echo "attempts: $attempt1, $(request_attempt "$session" "$request2"), $(request_attempt "$session" "$request3"), $(request_attempt "$session" "$request4")"
echo "instances: $instance1 -> $instance2 -> $instance3"
echo "checkpoints: $checkpoint1 -> $checkpoint2 -> $checkpoint3"

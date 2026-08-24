#!/bin/sh
set -eu

# This is Ampule's destructive, billable release gate. It operates only on an
# already-deployed ephemeral AWS stack and refuses to infer its target.
confirmation=${AMPULE_AWS_PROOF_CONFIRM:-}
[ "$confirmation" = "terminate-ephemeral-ampule-instances" ] || {
	echo 'set AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances' >&2
	exit 1
}

required_env='AMPULE_AWS_ACCOUNT_ID AMPULE_AWS_REGION AMPULE_AWS_ASG AMPULE_AWS_POOL AMPULE_AWS_AMI_ID AMPULE_AWS_LAUNCH_TEMPLATE_ID AMPULE_AWS_LAUNCH_TEMPLATE_VERSION AMPULE_AWS_TERMINATION_HOOK AMPULE_AWS_ADMISSION_POLICY_REVISION AMPULE_AWS_CHECKPOINT_BUCKET AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN AMPULE_AWS_DRAIN_DEADLINE_SECONDS AMPULE_EXECUTION_PROFILE_REVISION AMPULE_GUEST_KERNEL_DIGEST AMPULE_GUEST_IMAGE_DIGEST AMPULE_SESSION_API_IMAGE AMPULE_SESSION_API_REPLICAS AMPULE_OPERATOR_IMAGE AMPULE_OPERATOR_REPLICAS AMPULE_NODE_API_ORIGIN KUBE_CONTEXT NAMESPACE'
for name in $required_env; do
	eval "value=\${$name:-}"
	[ -n "$value" ] || { echo "missing required environment: $name" >&2; exit 1; }
done

namespace=$NAMESPACE
kubectl_bin=${KUBECTL:-kubectl}
aws_bin=${AWS:-aws}
api_origin=${AMPULE_API_ORIGIN:-http://127.0.0.1:18080}
ops_origin=${AMPULE_OPS_ORIGIN:-http://127.0.0.1:18082}
proof_timeout=${AMPULE_AWS_PROOF_TIMEOUT_SECONDS:-1800}
forced_hold=${AMPULE_AWS_FORCED_HOLD_SECONDS:-720}

for number in "$proof_timeout" "$forced_hold" "$AMPULE_AWS_DRAIN_DEADLINE_SECONDS"; do
	printf '%s\n' "$number" | grep -Eq '^[1-9][0-9]*$' || { echo 'proof timeouts and drain deadline must be positive integers' >&2; exit 1; }
done
[ "$proof_timeout" -ge 900 ] || { echo 'proof timeout must be at least 900 seconds' >&2; exit 1; }
[ "$AMPULE_AWS_DRAIN_DEADLINE_SECONDS" -gt 300 ] || { echo 'drain deadline must exceed the 300-second hook timeout so heartbeats are observable' >&2; exit 1; }
[ "$forced_hold" -ge $((AMPULE_AWS_DRAIN_DEADLINE_SECONDS + 120)) ] || { echo 'forced hold must outlive the drain deadline by at least 120 seconds so Retained is observable' >&2; exit 1; }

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
printf '%s\n' "$AMPULE_AWS_TERMINATION_HOOK" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9_.:/=+@-]{0,254}$' || { echo 'invalid termination-hook name' >&2; exit 1; }
printf '%s\n' "$namespace" | grep -Eq '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$' || { echo 'invalid Kubernetes namespace' >&2; exit 1; }
printf '%s\n' "$AMPULE_AWS_DRAIN_DEADLINE_SECONDS:$AMPULE_SESSION_API_REPLICAS:$AMPULE_OPERATOR_REPLICAS" | grep -Eq '^[1-9][0-9]*:[1-9][0-9]*:[1-9][0-9]*$' || { echo 'deadlines and replica counts must be positive integers' >&2; exit 1; }
[ "$AMPULE_SESSION_API_REPLICAS" -ge 2 ] || { echo 'production proof requires at least two session-api replicas' >&2; exit 1; }
[ "$AMPULE_OPERATOR_REPLICAS" -eq 1 ] || { echo 'production proof requires exactly one operator replica' >&2; exit 1; }
for digest in "$AMPULE_AWS_ADMISSION_POLICY_REVISION" "$AMPULE_EXECUTION_PROFILE_REVISION" "$AMPULE_GUEST_KERNEL_DIGEST" "$AMPULE_GUEST_IMAGE_DIGEST"; do
	printf '%s\n' "$digest" | grep -Eq '^sha256:[0-9a-f]{64}$' || { echo "invalid sha256 digest: $digest" >&2; exit 1; }
done
for image in "$AMPULE_SESSION_API_IMAGE" "$AMPULE_OPERATOR_IMAGE"; do
	printf '%s\n' "$image" | grep -Eq '^[^[:space:]@]+@sha256:[0-9a-f]{64}$' || { echo "image must be an exact repository@sha256 digest: $image" >&2; exit 1; }
done
printf '%s\n' "$AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN" | grep -Eq "^arn:aws:kms:$AMPULE_AWS_REGION:$AMPULE_AWS_ACCOUNT_ID:key/[0-9a-fA-F-]{36}$" || { echo 'checkpoint KMS key ARN does not match the approved account and region' >&2; exit 1; }
printf '%s\n' "$AMPULE_NODE_API_ORIGIN" | grep -Eq '^https://[A-Za-z0-9][A-Za-z0-9.-]*(:443)?$' || { echo 'node API origin must be a credential-free HTTPS DNS origin' >&2; exit 1; }
case "$AMPULE_NODE_API_ORIGIN" in *://*amazonaws.com*|*://[0-9]*.[0-9]*.[0-9]*.[0-9]*|*@*) echo 'node API origin must use stable private DNS, not an NLB hostname, IP address, or credentials' >&2; exit 1 ;; esac

caller_account=$($aws_bin sts get-caller-identity --region "$AMPULE_AWS_REGION" --query Account --output text)
[ "$caller_account" = "$AMPULE_AWS_ACCOUNT_ID" ] || {
	echo "AWS caller account $caller_account does not match the approved account" >&2
	exit 1
}

cluster_name=$($kubectl_bin --context "$KUBE_CONTEXT" config view --minify -o jsonpath='{.clusters[0].name}')
[ -n "$cluster_name" ] || { echo 'explicit Kubernetes context has no cluster' >&2; exit 1; }

diagnostics_root=${AMPULE_AWS_PROOF_DIAGNOSTICS_DIR:-${TMPDIR:-/tmp}}
[ -d "$diagnostics_root" ] || { echo "diagnostics root is not a directory: $diagnostics_root" >&2; exit 1; }
temporary_dir=$(mktemp -d "$diagnostics_root/ampule-aws-proof.XXXXXX")
chmod 0700 "$temporary_dir"
api_forward_pid=
ops_forward_pid=
cleanup() {
	status=$?
	trap - EXIT HUP INT TERM
	if [ "$status" -ne 0 ]; then
		if [ -n "${session:-}" ]; then
			curl -fsS -X POST "$api_origin/v1/sessions/$session/pause" \
				-H "Idempotency-Key: aws-proof-failure-$session" >"$temporary_dir/failure-session-pause.json" 2>"$temporary_dir/failure-session-pause.err" || true
		fi
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" scale deployment/execution-pool-operator \
			--replicas "$AMPULE_OPERATOR_REPLICAS" >"$temporary_dir/failure-operator-scale.log" 2>&1 || true
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" rollout status deployment/execution-pool-operator \
			--timeout=60s >"$temporary_dir/failure-operator-rollout.log" 2>&1 || true
		# Never issue a generic desired-capacity decrease from the failure trap:
		# doing so could select another protected/busy instance. Give the
		# reconciler a short chance to reach zero through exact fenced actions.
		failure_wait_end=$(( $(date +%s) + 60 ))
		while [ "$(date +%s)" -lt "$failure_wait_end" ]; do
			asg_desired_is 0 && break
			sleep 2
		done
		asg_json >"$temporary_dir/failure-asg.json" 2>&1 || true
		$aws_bin autoscaling describe-lifecycle-hooks --region "$AMPULE_AWS_REGION" --auto-scaling-group-name "$AMPULE_AWS_ASG" --output json >"$temporary_dir/failure-hooks.json" 2>&1 || true
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get executionpool "$AMPULE_AWS_POOL" -o yaml >"$temporary_dir/failure-execution-pool.yaml" 2>&1 || true
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get pods -o wide >"$temporary_dir/failure-pods.txt" 2>&1 || true
		chmod -R go-rwx "$temporary_dir"
		echo "AWS proof stopped. The session was paused when possible; the operator was restored and given a bounded chance to reconcile. No generic scale-in was issued." >&2
		echo "diagnostics preserved at: $temporary_dir" >&2
		echo "inspect: $aws_bin autoscaling describe-auto-scaling-groups --region $AMPULE_AWS_REGION --auto-scaling-group-names $AMPULE_AWS_ASG" >&2
		for instance in ${instance1:-} ${instance2:-} ${instance3:-}; do
			[ -z "$instance" ] || echo "after inspection only: $aws_bin autoscaling terminate-instance-in-auto-scaling-group --region $AMPULE_AWS_REGION --instance-id $instance --no-should-decrement-desired-capacity" >&2
		done
	else
		rm -rf -- "$temporary_dir"
	fi
	for pid in "$api_forward_pid" "$ops_forward_pid"; do
		[ -z "$pid" ] || kill "$pid" >/dev/null 2>&1 || true
		[ -z "$pid" ] || wait "$pid" 2>/dev/null || true
	done
	exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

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
	curl -fsS -X POST -H "$operator_auth" -H 'Content-Type: application/json' \
		--data "$(jq -nc --arg pool "$AMPULE_AWS_POOL" '{execution_pool:$pool}')" \
		"$ops_origin/internal/v1/capacity/node-inventory"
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
	asg_json | jq -e --argjson desired "$1" '(.AutoScalingGroups | length) == 1 and .AutoScalingGroups[0].DesiredCapacity == $desired' >/dev/null
}

instance_absent() {
	asg_json | jq -e --arg id "$1" '(.AutoScalingGroups | length) == 1 and ([.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id)] | length) == 0' >/dev/null
}

instance_lifecycle_is() {
	asg_json | jq -e --arg id "$1" --arg lifecycle "$2" \
		'(.AutoScalingGroups | length) == 1 and ([.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id and .LifecycleState == $lifecycle)] | length) == 1' >/dev/null
}

node_is_busy() {
	inventory | jq -e --arg id "$1" '.truncated == false and ([.items[] | select(.node_id == $id and .active == true)] | length) == 1' >/dev/null
}

fleet_is_empty() {
	asg_json | jq -e '(.AutoScalingGroups | length) == 1 and ([.AutoScalingGroups[0].Instances[] | select(.LifecycleState != "Terminated")] | length) == 0' >/dev/null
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

active_node() {
	# This release gate deliberately runs one session against a one-slot fleet.
	# Capture the node while the request is still running so a fast scale-in
	# cannot erase the attempt-to-instance evidence.
	inventory | jq -er 'select(.truncated == false) | [.items[] | select(.state == "busy" and .active == true)] | if length == 1 then .[0].node_id else empty end'
}

instance_from_node() {
	printf '%s\n' "$1" | awk -F/ '{print $NF}' | grep -E '^i-[0-9a-f]{8,17}$'
}

assert_instance_identity() {
	instance=$1
	$aws_bin ec2 describe-instances --region "$AMPULE_AWS_REGION" --instance-ids "$instance" --output json | jq -e \
		--arg ami "$AMPULE_AWS_AMI_ID" --arg lt "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" --arg ltv "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" '
		(.Reservations | length) == 1 and
		(.Reservations[0].Instances | length) == 1 and
		.Reservations[0].Instances[0].ImageId == $ami and
		.Reservations[0].Instances[0].LaunchTemplate.LaunchTemplateId == $lt and
		(.Reservations[0].Instances[0].LaunchTemplate.Version | tostring) == $ltv and
		.Reservations[0].Instances[0].CpuOptions.NestedVirtualization == "enabled" and
		.Reservations[0].Instances[0].PublicIpAddress == null and
		.Reservations[0].Instances[0].State.Name == "running"' >/dev/null
}

instance_ec2_state_is() {
	$aws_bin ec2 describe-instances --region "$AMPULE_AWS_REGION" --instance-ids "$1" --output json | \
		jq -e --arg state "$2" '(.Reservations | length) == 1 and (.Reservations[0].Instances | length) == 1 and .Reservations[0].Instances[0].State.Name == $state' >/dev/null
}

deployment_matches() {
	name=$1 container=$2 image=$3 replicas=$4
	$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get deployment "$name" -o json | jq -e \
		--arg container "$container" --arg image "$image" --argjson replicas "$replicas" '
		.spec.replicas == $replicas and
		.status.observedGeneration == .metadata.generation and
		.status.updatedReplicas == $replicas and
		.status.readyReplicas == $replicas and
		.status.availableReplicas == $replicas and
		([.spec.template.spec.containers[] | select(.name == $container and .image == $image)] | length) == 1' >/dev/null
}

execution_pool_matches() {
	$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get executionpool "$AMPULE_AWS_POOL" -o json | jq -e \
		--arg pool "$AMPULE_AWS_POOL" --arg account "$AMPULE_AWS_ACCOUNT_ID" --arg region "$AMPULE_AWS_REGION" \
		--arg asg "$AMPULE_AWS_ASG" --arg lt "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" --arg ltv "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" \
		--arg policy "$AMPULE_AWS_ADMISSION_POLICY_REVISION" --arg hook "$AMPULE_AWS_TERMINATION_HOOK" \
		--arg profile "$AMPULE_EXECUTION_PROFILE_REVISION" --argjson deadline "$AMPULE_AWS_DRAIN_DEADLINE_SECONDS" '
		.metadata.name == $pool and
		.spec.provider == "aws-asg" and .spec.architecture == "amd64" and
		.spec.executionProfileRevision == $profile and
		.spec.limits.minNodes == 0 and .spec.limits.maxMicroVMsPerNode == 1 and .spec.limits.maxNodes >= 1 and
		.spec.aws.accountID == $account and .spec.aws.region == $region and
		.spec.aws.autoScalingGroupName == $asg and .spec.aws.launchTemplateID == $lt and
		.spec.aws.launchTemplateVersion == $ltv and .spec.aws.admissionPolicyRevision == $policy and
		.spec.aws.terminationHookName == $hook and .spec.aws.drainDeadlineSeconds == $deadline and
		.status.observedGeneration == .metadata.generation and
		.status.desiredNodes == 0 and .status.asgDesiredNodes == 0 and .status.asgCurrentNodes == 0 and
		.status.registeredNodes == 0 and .status.readyNodes == 0 and .status.busyNodes == 0 and
		.status.drainingNodes == 0 and .status.queuedRequests == 0 and
		([.status.conditions[]? | select(.type == "Ready" and .status == "True")] | length) == 1' >/dev/null
}

create_request() {
	session=$1 key=$2 body=$3
	curl -fsS -X POST "$api_origin/v1/sessions/$session/requests" \
		-H 'Content-Type: application/json' -H "Idempotency-Key: $key" --data "$body" | jq -er .id
}

stream_snapshot() {
	session=$1 cursor=$2 output=$3
	set +e
	curl -fsS --max-time 5 "$api_origin/v1/sessions/$session/stream?cursor=$cursor" >"$output"
	status=$?
	set -e
	case "$status" in 0|28) ;; *) return "$status" ;; esac
}

current_stream_cursor() {
	output=$temporary_dir/cursor-stream
	stream_snapshot "$1" 0 "$output"
	awk '/^id: [0-9]+$/ { value=$2 } END { print value+0 }' "$output"
}

stream_contains_request_output() {
	session=$1 cursor=$2 attempt=$3 marker=$4 output=$temporary_dir/stream-$attempt
	stream_snapshot "$session" "$cursor" "$output"
	awk '/^data: / { print substr($0, 7) }' "$output" | jq -e \
		--arg attempt "$attempt" --arg marker "$marker" \
		'select(.event == "process.output" and .run_id == $attempt and (.data_utf8 | contains($marker)))' >/dev/null
}

list_checkpoint_keys() {
	$aws_bin s3api list-objects-v2 --region "$AMPULE_AWS_REGION" --bucket "$AMPULE_AWS_CHECKPOINT_BUCKET" --output json | \
		jq -r '.Contents[]?.Key | select(test("^workspace/(blobs|manifests)/sha256/[0-9a-f]{64}[.](ext4[.]gz|json)$"))' | sort
}

assert_session_profile() {
	curl -fsS "$api_origin/v1/sessions/$1" | jq -e \
		--arg pool "$AMPULE_AWS_POOL" --arg revision "$AMPULE_EXECUTION_PROFILE_REVISION" \
		--arg kernel "$AMPULE_GUEST_KERNEL_DIGEST" --arg image "$AMPULE_GUEST_IMAGE_DIGEST" '
		.execution_pool == $pool and .execution_profile.revision == $revision and
		.execution_profile.architecture == "amd64" and
		.execution_profile.guest_kernel_digest == $kernel and
		.execution_profile.guest_image_digest == $image' >/dev/null
}

echo '[1/9] proving exact production deployment, fleet policy, lifecycle hook, and empty fleet'
$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get deployment session-api -o json | jq -e '
	([.spec.template.spec.containers[0].env[].name] | contains(["AMPULE_NODE_AWS_FLEET_CATALOG_PATH","AMPULE_NODE_API_TLS_CERT_PATH","AMPULE_NODE_API_TLS_KEY_PATH"])) and
	([.spec.template.spec.containers[0].env[].name] | contains(["AMPULE_NODE_BOOTSTRAP_SECRET_PATH"]) | not)' >/dev/null
wait_until 'exact ready session-api deployment' deployment_matches session-api session-api "$AMPULE_SESSION_API_IMAGE" "$AMPULE_SESSION_API_REPLICAS"
wait_until 'exact ready execution-pool operator deployment' deployment_matches execution-pool-operator operator "$AMPULE_OPERATOR_IMAGE" "$AMPULE_OPERATOR_REPLICAS"
wait_until 'ready exact ExecutionPool identity' execution_pool_matches
$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get service node-api -o json | jq -e '
	.spec.type == "LoadBalancer" and
	.metadata.annotations["service.beta.kubernetes.io/aws-load-balancer-scheme"] == "internal" and
	([.spec.ports[] | select(.port == 443 and .targetPort == "node-http")] | length) == 1 and
	([.status.loadBalancer.ingress[]? | select(.hostname != null and .hostname != "")] | length) == 1' >/dev/null
asg_json >"$temporary_dir/asg.json"
jq -e '(.AutoScalingGroups | length) == 1 and
	.AutoScalingGroups[0].DesiredCapacity == 0 and .AutoScalingGroups[0].MinSize == 0 and
	.AutoScalingGroups[0].NewInstancesProtectedFromScaleIn == true and
	.AutoScalingGroups[0].InstanceLifecyclePolicy.RetentionTriggers.TerminateHookAbandon == "retain" and
	([.AutoScalingGroups[0].Instances[] | select(.LifecycleState != "Terminated")] | length) == 0' "$temporary_dir/asg.json" >/dev/null
$aws_bin autoscaling describe-lifecycle-hooks --region "$AMPULE_AWS_REGION" \
	--auto-scaling-group-name "$AMPULE_AWS_ASG" --output json >"$temporary_dir/hooks.json"
jq -e --arg hook "$AMPULE_AWS_TERMINATION_HOOK" '
	(.LifecycleHooks | length) == 1 and .LifecycleHooks[0].LifecycleHookName == $hook and
	.LifecycleHooks[0].LifecycleTransition == "autoscaling:EC2_INSTANCE_TERMINATING" and
	.LifecycleHooks[0].HeartbeatTimeout == 300 and .LifecycleHooks[0].DefaultResult == "ABANDON"' "$temporary_dir/hooks.json" >/dev/null
$aws_bin ec2 describe-launch-template-versions --region "$AMPULE_AWS_REGION" \
	--launch-template-id "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" --versions "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" \
	--output json >"$temporary_dir/launch-template.json"
jq -e --arg ami "$AMPULE_AWS_AMI_ID" --arg version "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" '
	(.LaunchTemplateVersions | length) == 1 and
	(.LaunchTemplateVersions[0].VersionNumber | tostring) == $version and
	.LaunchTemplateVersions[0].LaunchTemplateData.ImageId == $ami and
	.LaunchTemplateVersions[0].LaunchTemplateData.CpuOptions.NestedVirtualization == "enabled" and
	.LaunchTemplateVersions[0].LaunchTemplateData.NetworkInterfaces[0].AssociatePublicIpAddress == false and
	.LaunchTemplateVersions[0].LaunchTemplateData.MetadataOptions.HttpTokens == "required" and
	.LaunchTemplateVersions[0].LaunchTemplateData.MetadataOptions.HttpPutResponseHopLimit == 1' "$temporary_dir/launch-template.json" >/dev/null
jq -er '.LaunchTemplateVersions[0].LaunchTemplateData.UserData' "$temporary_dir/launch-template.json" | base64 -d >"$temporary_dir/launch-user-data"
grep -Fx "      AMPULE_POOL=$AMPULE_AWS_POOL" "$temporary_dir/launch-user-data" >/dev/null
grep -Fx "      AMPULE_CONTROL_PLANE_URL=$AMPULE_NODE_API_ORIGIN" "$temporary_dir/launch-user-data" >/dev/null
grep -Fx "      AMPULE_CHECKPOINT_BUCKET=$AMPULE_AWS_CHECKPOINT_BUCKET" "$temporary_dir/launch-user-data" >/dev/null
grep -Fx "      AMPULE_CHECKPOINT_REGION=$AMPULE_AWS_REGION" "$temporary_dir/launch-user-data" >/dev/null
$aws_bin s3api get-bucket-encryption --region "$AMPULE_AWS_REGION" --bucket "$AMPULE_AWS_CHECKPOINT_BUCKET" --output json >"$temporary_dir/bucket-encryption.json"
jq -e --arg key "$AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN" '
	([.ServerSideEncryptionConfiguration.Rules[] |
	 select(.ApplyServerSideEncryptionByDefault.SSEAlgorithm == "aws:kms" and
	 .ApplyServerSideEncryptionByDefault.KMSMasterKeyID == $key)] | length) == 1' "$temporary_dir/bucket-encryption.json" >/dev/null
list_checkpoint_keys >"$temporary_dir/checkpoint-keys-before"

run_id="aws-proof-$(date +%s)-$$"
marker="AMPULE_AWS_COLD_$run_id"
forced_marker="AMPULE_AWS_FORCED_$run_id"

echo '[2/9] scaling zero to one and committing an S3/KMS workspace checkpoint'
session=$(curl -fsS -X POST "$api_origin/v1/sessions" -H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_id-session" --data '{"harness":"raw-process"}' | jq -er .id)
curl -fsS "$api_origin/v1/sessions/$session" | jq -e --arg pool "$AMPULE_AWS_POOL" '.execution_pool == $pool' >/dev/null
body=$(jq -nc --arg marker "$marker" '{input:{argv:["/bin/sh","-lc",("printf %s " + ($marker|@sh) + " > /workspace/aws-marker; sleep 20")],cwd:"/workspace"}}')
request1=$(create_request "$session" "$run_id-request-1" "$body")
wait_request "$session" "$request1" running
node1=$(active_node)
instance1=$(instance_from_node "$node1")
assert_instance_identity "$instance1"
assert_session_profile "$session"
wait_request "$session" "$request1"
checkpoint1=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
attempt1=$(request_attempt "$session" "$request1")

echo '[3/9] draining to zero through the lifecycle hook'
wait_until 'ASG desired capacity zero' asg_desired_is 0
wait_until 'first instance termination' instance_absent "$instance1"
wait_until 'first EC2 instance termination' instance_ec2_state_is "$instance1" terminated

echo '[4/9] cold-restoring on a distinct EC2 host'
cold_stream_cursor=$(current_stream_cursor "$session")
body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/aws-marker; sleep 20"],"cwd":"/workspace"}}'
request2=$(create_request "$session" "$run_id-request-2" "$body")
wait_request "$session" "$request2" running
node2=$(active_node)
instance2=$(instance_from_node "$node2")
[ "$instance2" != "$instance1" ] || { echo 'cold restore reused the terminated EC2 instance' >&2; exit 1; }
assert_instance_identity "$instance2"
wait_request "$session" "$request2"
attempt2=$(request_attempt "$session" "$request2")
checkpoint2=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
[ "$checkpoint2" != "$checkpoint1" ] || { echo 'checkpoint did not advance after cold restore' >&2; exit 1; }
stream_contains_request_output "$session" "$cold_stream_cursor" "$attempt2" "$marker" || { echo 'cold-restored marker missing from the second request output' >&2; exit 1; }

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
wait_until 'ABANDON retention after the graceful-drain deadline' instance_lifecycle_is "$instance2" 'Terminating:Retained'
instance_ec2_state_is "$instance2" running || {
	echo 'Terminating:Retained instance was not still running after ABANDON' >&2
	exit 1
}
state=$(curl -fsS "$api_origin/v1/sessions/$session/requests/$request3" | jq -er .state)
[ "$state" = running ] || { echo "forced request reached $state before Retained was observed" >&2; exit 1; }
wait_request "$session" "$request3"
checkpoint3=$(curl -fsS "$api_origin/v1/sessions/$session" | jq -er .latest_checkpoint_id)
[ "$checkpoint3" != "$checkpoint2" ] || { echo 'forced-drain request did not commit a checkpoint' >&2; exit 1; }
wait_until 'safe cleanup of the retained instance' instance_ec2_state_is "$instance2" terminated

echo '[7/9] restoring the forced-drain checkpoint on its replacement'
forced_stream_cursor=$(current_stream_cursor "$session")
body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/forced-marker"],"cwd":"/workspace"}}'
request4=$(create_request "$session" "$run_id-request-4" "$body")
wait_request "$session" "$request4" running
node3=$(active_node)
instance3=$(instance_from_node "$node3")
[ "$instance3" != "$instance2" ] || { echo 'forced termination did not move work to a replacement host' >&2; exit 1; }
assert_instance_identity "$instance3"
wait_request "$session" "$request4"
attempt4=$(request_attempt "$session" "$request4")
stream_contains_request_output "$session" "$forced_stream_cursor" "$attempt4" "$forced_marker" || { echo 'forced-drain marker missing from the replacement request output' >&2; exit 1; }

echo '[8/9] verifying new checkpoint objects use the exact KMS key and final scale-to-zero'
list_checkpoint_keys >"$temporary_dir/checkpoint-keys-after"
comm -13 "$temporary_dir/checkpoint-keys-before" "$temporary_dir/checkpoint-keys-after" >"$temporary_dir/checkpoint-keys-new"
[ "$(wc -l <"$temporary_dir/checkpoint-keys-new" | tr -d ' ')" -ge 2 ] || { echo 'proof produced fewer than two new content-addressed checkpoint objects' >&2; exit 1; }
while IFS= read -r key; do
	$aws_bin s3api head-object --region "$AMPULE_AWS_REGION" --bucket "$AMPULE_AWS_CHECKPOINT_BUCKET" --key "$key" --output json | jq -e \
		--arg kms "$AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN" '.ServerSideEncryption == "aws:kms" and .SSEKMSKeyId == $kms' >/dev/null || {
		echo "new checkpoint object is not protected by the expected KMS key: $key" >&2
		exit 1
	}
done <"$temporary_dir/checkpoint-keys-new"
wait_until 'final ASG desired capacity zero' asg_desired_is 0
wait_until 'final execution fleet empty' fleet_is_empty

echo '[9/9] AWS production proof passed'
echo "session: $session"
echo "attempts: $attempt1, $attempt2, $(request_attempt "$session" "$request3"), $attempt4"
echo "instances: $instance1 -> $instance2 -> $instance3"
echo "checkpoints: $checkpoint1 -> $checkpoint2 -> $checkpoint3"

# Shared by the guarded AWS proof and its offline contract fixtures.
# Sourcing this file defines functions only; it performs no I/O.

asg_json() {
	$aws_bin autoscaling describe-auto-scaling-groups --region "$AMPULE_AWS_REGION" \
		--auto-scaling-group-names "$AMPULE_AWS_ASG" --output json
}

asg_desired_is() {
	asg_json | jq -e --argjson desired "$1" '(.AutoScalingGroups | length) == 1 and .AutoScalingGroups[0].DesiredCapacity == $desired' >/dev/null
}

cleanup() {
	status=$?
	trap - EXIT HUP INT TERM
	if [ "$status" -ne 0 ]; then
		if [ -n "${proof_session_id:-}" ]; then
			# This is the only cleanup mutation: pause the session this proof
			# created. Never change an operator or fleet during failed preflight.
			curl -fsS --max-time 20 -X POST "$api_origin/v1/sessions/$proof_session_id/pause" \
				-H "Idempotency-Key: aws-proof-failure-$proof_session_id" >"$temporary_dir/failure-session-pause.json" 2>"$temporary_dir/failure-session-pause.err" || true
			failure_wait_end=$(( $(date +%s) + 60 ))
			while [ "$(date +%s)" -lt "$failure_wait_end" ]; do
				asg_desired_is 0 && break
				sleep 2
			done
		fi
		asg_json >"$temporary_dir/failure-asg.json" 2>&1 || true
		$aws_bin autoscaling describe-lifecycle-hooks --region "$AMPULE_AWS_REGION" --auto-scaling-group-name "$AMPULE_AWS_ASG" --output json >"$temporary_dir/failure-hooks.json" 2>&1 || true
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get executionpool "$AMPULE_AWS_POOL" -o yaml >"$temporary_dir/failure-execution-pool.yaml" 2>&1 || true
		$kubectl_bin --context "$KUBE_CONTEXT" -n "$namespace" get pods -o wide >"$temporary_dir/failure-pods.txt" 2>&1 || true
		chmod -R go-rwx "$temporary_dir"
		echo "AWS proof stopped. Only the proof-created session was paused when present. Operator replicas and fleet capacity were not changed by cleanup." >&2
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

wait_request() {
	session=$1 request=$2 wanted=${3:-completed}
	end=$(( $(date +%s) + proof_timeout ))
	while :; do
		state=$(curl -fsS "$api_origin/v1/sessions/$session/requests/$request" | jq -er .state)
		[ "$state" = "$wanted" ] && return 0
		case "$state" in
			completed|failed|cancelled)
				echo "request $request reached terminal state $state before $wanted was observed" >&2
				return 1 ;;
		esac
		[ "$(date +%s)" -lt "$end" ] || { echo "request $request did not reach $wanted" >&2; return 1; }
		sleep 2
	done
}

assert_instance_identity() {
	instance=$1
	# Launch-template membership belongs to Auto Scaling's instance record,
	# not EC2 DescribeInstances. Require the exact group and member first.
	asg_json | jq -e --arg asg "$AMPULE_AWS_ASG" --arg id "$instance" \
		--arg lt "$AMPULE_AWS_LAUNCH_TEMPLATE_ID" --arg ltv "$AMPULE_AWS_LAUNCH_TEMPLATE_VERSION" '
		(.AutoScalingGroups | length) == 1 and
		.AutoScalingGroups[0].AutoScalingGroupName == $asg and
		([.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id)] | length) == 1 and
		([.AutoScalingGroups[0].Instances[] | select(.InstanceId == $id and
		 .LaunchTemplate.LaunchTemplateId == $lt and
		 (.LaunchTemplate.Version | tostring) == $ltv)] | length) == 1' >/dev/null || return 1
	$aws_bin ec2 describe-instances --region "$AMPULE_AWS_REGION" --instance-ids "$instance" --output json | jq -e \
		--arg ami "$AMPULE_AWS_AMI_ID" --arg id "$instance" '
		(.Reservations | length) == 1 and
		(.Reservations[0].Instances | length) == 1 and
		.Reservations[0].Instances[0].InstanceId == $id and
		.Reservations[0].Instances[0].ImageId == $ami and
		.Reservations[0].Instances[0].CpuOptions.NestedVirtualization == "enabled" and
		.Reservations[0].Instances[0].PublicIpAddress == null and
		.Reservations[0].Instances[0].State.Name == "running"' >/dev/null
}

stream_snapshot() {
	session=$1 cursor=$2 output=$3
	set +e
	curl -fsS --max-time 5 "$api_origin/v1/sessions/$session/stream?cursor=$cursor" >"$output"
	status=$?
	set -e
	case "$status" in 0|28) ;; *) return "$status" ;; esac
}

stream_contains_request_output() {
	session=$1 cursor=$2 request=$3 marker=$4 output=$temporary_dir/stream-$3
	stream_snapshot "$session" "$cursor" "$output"
	# The guest supervisor's run_id is RequestID, not ExecutionAttempt.ID.
	awk '/^data: / { print substr($0, 7) }' "$output" | jq -e \
		--arg request "$request" --arg marker "$marker" \
		'select(.event == "process.output" and .run_id == $request and (.data_utf8 | contains($marker)))' >/dev/null
}

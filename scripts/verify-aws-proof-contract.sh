#!/bin/sh
set -eu

script=scripts/verify-aws-production.sh
helpers=scripts/lib/aws-proof.sh
sh -n "$script"
sh -n "$helpers"
python3 -m unittest -v scripts/test_aws_proof.py

temporary_dir=$(mktemp -d)
trap 'rm -rf -- "$temporary_dir"' EXIT HUP INT TERM
if env -i PATH="$PATH" sh "$script" >"$temporary_dir/out" 2>"$temporary_dir/err"; then
	echo 'AWS production proof ran without the destructive confirmation guard' >&2
	exit 1
fi
grep -F 'AMPULE_AWS_PROOF_CONFIRM=terminate-ephemeral-ampule-instances' "$temporary_dir/err" >/dev/null

require_text() {
	grep -F "$1" "$script" "$helpers" >/dev/null || {
		echo "AWS proof is missing fail-closed contract text: $1" >&2
		exit 1
	}
}

# Make accidental weakening of the destructive release gate visible in normal
# CI. Real lifecycle behavior is still proved only against an isolated AWS
# deployment.
require_text 'NAMESPACE'
require_text 'AMPULE_AWS_CHECKPOINT_KMS_KEY_ARN'
require_text 'AMPULE_AWS_DRAIN_DEADLINE_SECONDS'
require_text 'AMPULE_SESSION_API_IMAGE'
require_text 'AMPULE_OPERATOR_IMAGE'
require_text 'AMPULE_GUEST_KERNEL_DIGEST'
require_text 'AMPULE_GUEST_IMAGE_DIGEST'
require_text 'Terminating:Retained'
require_text 'InstanceLifecyclePolicy.RetentionTriggers.TerminateHookAbandon == "retain"'
require_text '.LifecycleHooks | length) == 1'
require_text '.HeartbeatTimeout == 300'
require_text '.CpuOptions.NestedVirtualization == "enabled"'
require_text 'checkpoint-keys-new'
require_text 'diagnostics preserved at:'
require_text 'stream_contains_request_output'
require_text 'stream_contains_request_output "$session" "$cold_stream_cursor" "$request2"'
require_text 'stream_contains_request_output "$session" "$forced_stream_cursor" "$request4"'
if grep -F 'autoscaling set-desired-capacity' "$script" "$helpers" >/dev/null; then
	echo 'AWS proof failure cleanup must not issue a generic desired-capacity decrease' >&2
	exit 1
fi

echo 'AWS proof contract verification passed'

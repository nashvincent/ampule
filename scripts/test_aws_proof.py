"""Offline fixtures for the shell functions used by the destructive AWS proof.

The subprocess PATH contains only local text utilities. AWS, Kubernetes, and
HTTP responses are shell fixtures; no cloud or cluster credentials are used.
"""

import copy
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
HELPERS = ROOT / "scripts/lib/aws-proof.sh"

# EC2 DescribeInstances deliberately has no LaunchTemplate property. That
# evidence comes from Auto Scaling's exact member record instead.
EC2_RESPONSE = {
    "Reservations": [{"Instances": [{
        "InstanceId": "i-0123456789abcdef0",
        "ImageId": "ami-0123456789abcdef0",
        "CpuOptions": {"NestedVirtualization": "enabled"},
        "State": {"Name": "running"},
    }]}],
}
ASG_RESPONSE = {
    "AutoScalingGroups": [{
        "AutoScalingGroupName": "ampule-proof",
        "DesiredCapacity": 0,
        "Instances": [{
            "InstanceId": "i-0123456789abcdef0",
            "LaunchTemplate": {
                "LaunchTemplateId": "lt-0123456789abcdef0", "Version": "7",
            },
        }],
    }],
}

SHELL_FIXTURES = r'''
set -eu
. "$HELPERS"
aws_bin=fixture_aws
kubectl_bin=fixture_kubectl
api_origin=http://fixture.invalid
namespace=ampule
proof_timeout=1800
api_forward_pid=
ops_forward_pid=
fixture_aws() {
    printf 'aws %s\n' "$*" >>"$CALL_LOG"
    case "$1 $2" in
        'autoscaling describe-auto-scaling-groups') printf '%s\n' "$ASG_RESPONSE" ;;
        'autoscaling describe-lifecycle-hooks') printf '{"LifecycleHooks":[]}\n' ;;
        'ec2 describe-instances') printf '%s\n' "$EC2_RESPONSE" ;;
        *) echo 'unexpected AWS operation' >&2; return 97 ;;
    esac
}
fixture_kubectl() {
    printf 'kubectl %s\n' "$*" >>"$CALL_LOG"
    case "$*" in
        '--context fixture -n ampule get '*) printf '{}\n' ;;
        *) echo 'unexpected Kubernetes operation' >&2; return 97 ;;
    esac
}
curl() {
    printf 'curl %s\n' "$*" >>"$CALL_LOG"
    printf '%s\n' "$HTTP_RESPONSE"
}
sleep() { echo 'unexpected polling delay' >&2; return 98; }
'''


class AWSProofFixtures(unittest.TestCase):
    def run_helper(self, body, *, asg=None, ec2=None, http="{}", extra=None):
        with tempfile.TemporaryDirectory(prefix="ampule-proof-fixture-") as directory:
            root = Path(directory)
            binaries = root / "bin"
            binaries.mkdir()
            # A future accidental raw aws/curl/kubectl invocation must fail,
            # not fall through to the developer's installed clients.
            for command in ("jq", "awk", "date", "chmod", "rm"):
                executable = shutil.which(command)
                self.assertIsNotNone(executable, f"missing fixture dependency: {command}")
                (binaries / command).symlink_to(executable)
            diagnostics = root / "diagnostics"
            diagnostics.mkdir()
            call_log = root / "calls"
            env = {
                "PATH": str(binaries),
                "HELPERS": str(HELPERS),
                "temporary_dir": str(diagnostics),
                "CALL_LOG": str(call_log),
                "ASG_RESPONSE": json.dumps(asg if asg is not None else ASG_RESPONSE),
                "EC2_RESPONSE": json.dumps(ec2 if ec2 is not None else EC2_RESPONSE),
                "HTTP_RESPONSE": http,
                "AMPULE_AWS_REGION": "us-east-1",
                "AMPULE_AWS_ASG": "ampule-proof",
                "AMPULE_AWS_POOL": "default",
                "AMPULE_AWS_AMI_ID": "ami-0123456789abcdef0",
                "AMPULE_AWS_LAUNCH_TEMPLATE_ID": "lt-0123456789abcdef0",
                "AMPULE_AWS_LAUNCH_TEMPLATE_VERSION": "7",
                "KUBE_CONTEXT": "fixture",
            }
            env.update(extra or {})
            result = subprocess.run(
                ["/bin/sh", "-c", SHELL_FIXTURES + "\n" + body],
                env=env, cwd=ROOT, text=True, capture_output=True, timeout=5,
            )
            calls = call_log.read_text() if call_log.exists() else ""
            return result, calls

    def assert_result(self, result, expected=0):
        self.assertEqual(result.returncode, expected, result.stdout + result.stderr)

    def test_real_ec2_and_asg_shapes_accept_exact_instance(self):
        result, calls = self.run_helper('assert_instance_identity i-0123456789abcdef0')
        self.assert_result(result)
        self.assertIn("autoscaling describe-auto-scaling-groups", calls)
        self.assertIn("ec2 describe-instances", calls)

    def test_asg_mismatch_is_rejected_before_ec2_lookup(self):
        for field, value in (
            ("AutoScalingGroupName", "unapproved"),
            ("Instances", []),
            ("Instances", ASG_RESPONSE["AutoScalingGroups"][0]["Instances"] * 2),
        ):
            with self.subTest(field=field, value=value):
                response = copy.deepcopy(ASG_RESPONSE)
                response["AutoScalingGroups"][0][field] = value
                result, calls = self.run_helper(
                    'assert_instance_identity i-0123456789abcdef0', asg=response,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("ec2 describe-instances", calls)

    def test_wrong_launch_template_is_rejected(self):
        for field in ("LaunchTemplateId", "Version"):
            with self.subTest(field=field):
                response = copy.deepcopy(ASG_RESPONSE)
                response["AutoScalingGroups"][0]["Instances"][0]["LaunchTemplate"][field] = "wrong"
                result, _ = self.run_helper(
                    'assert_instance_identity i-0123456789abcdef0', asg=response,
                )
                self.assertNotEqual(result.returncode, 0)

    def test_wrong_ec2_instance_or_runtime_identity_is_rejected(self):
        for field, value in (
            ("InstanceId", "i-11111111111111111"),
            ("ImageId", "ami-11111111111111111"),
            ("CpuOptions", {"NestedVirtualization": "disabled"}),
            ("PublicIpAddress", "192.0.2.1"),
            ("State", {"Name": "terminated"}),
        ):
            with self.subTest(field=field):
                response = copy.deepcopy(EC2_RESPONSE)
                response["Reservations"][0]["Instances"][0][field] = value
                result, _ = self.run_helper(
                    'assert_instance_identity i-0123456789abcdef0', ec2=response,
                )
                self.assertNotEqual(result.returncode, 0)

    def test_native_output_uses_request_id_not_attempt_id(self):
        stream = '\n'.join([
            'id: 42', 'event: lifecycle',
            'data: {"event":"process.output","run_id":"req_restore","data_utf8":"MARKER"}',
            '', 'id: 43', 'event: lifecycle',
            'data: {"event":"run.exited","run_id":"req_restore","exit_code":0}', '',
        ])
        result, _ = self.run_helper(
            'stream_contains_request_output ses_test 41 req_restore MARKER', http=stream,
        )
        self.assert_result(result)
        result, _ = self.run_helper(
            'stream_contains_request_output ses_test 41 att_restore MARKER', http=stream,
        )
        self.assertNotEqual(result.returncode, 0)

    def test_unrelated_request_or_non_output_marker_does_not_pass(self):
        for event in (
            {"event": "process.output", "run_id": "req_other", "data_utf8": "MARKER"},
            {"event": "run.started", "run_id": "req_restore", "argv": ["echo", "MARKER"]},
        ):
            with self.subTest(event=event):
                result, _ = self.run_helper(
                    'stream_contains_request_output ses_test 41 req_restore MARKER',
                    http="data: " + json.dumps(event) + "\n",
                )
                self.assertNotEqual(result.returncode, 0)

    def test_completed_before_running_fails_without_polling(self):
        result, calls = self.run_helper(
            'wait_request ses_test req_fast running', http='{"state":"completed"}',
        )
        self.assert_result(result, 1)
        self.assertIn("terminal state completed before running", result.stderr)
        self.assertNotIn("polling delay", result.stderr)
        self.assertEqual(calls.count("curl "), 1)

    def test_completed_request_satisfies_completed_wait(self):
        result, _ = self.run_helper(
            'wait_request ses_test req_done', http='{"state":"completed"}',
        )
        self.assert_result(result)

    def test_preflight_failure_cleanup_has_no_mutations(self):
        result, calls = self.run_helper('set +e; false; cleanup')
        self.assert_result(result, 1)
        self.assertNotIn("curl ", calls)
        self.assertNotIn("scale ", calls)
        self.assertNotIn("terminate", calls)
        self.assertNotIn("set-desired-capacity", calls)
        self.assertIn("get executionpool", calls)
        self.assertIn("diagnostics preserved at:", result.stderr)

    def test_failure_cleanup_only_pauses_proof_owned_session(self):
        result, calls = self.run_helper(
            'session=ses_unrelated; set +e; false; cleanup',
            extra={"proof_session_id": "ses_owned"},
        )
        self.assert_result(result, 1)
        self.assertIn("-X POST http://fixture.invalid/v1/sessions/ses_owned/pause", calls)
        self.assertNotIn("ses_unrelated", calls)
        self.assertNotIn("scale ", calls)
        self.assertNotIn("set-desired-capacity", calls)


if __name__ == "__main__":
    unittest.main()

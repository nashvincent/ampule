#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
cd "$repo_root"

bash -n scripts/build-guest-image.sh deploy/aws/ami/install-execution-host.sh deploy/aws/ami/verify-package.sh
sh -n deploy/aws/runtime/ampule-aws-bootstrap deploy/aws/runtime/ampule-preflight deploy/aws/runtime/ampule-network-setup

python3 - <<'PY'
import ast, json, pathlib, re

for path in (
    pathlib.Path("deploy/aws/runtime/ampule-model-credentials"),
    pathlib.Path("deploy/aws/ami/generate-release-metadata.py"),
):
    ast.parse(path.read_text(encoding="utf-8"), filename=str(path))

lock = json.loads(pathlib.Path("deploy/aws/ami/artifacts.lock.json").read_text(encoding="utf-8"))
for section in ("firecracker", "guestKernel", "guestBase"):
    digest = lock[section]["sha256"]
    if not re.fullmatch(r"[a-f0-9]{64}", digest):
        raise SystemExit(f"{section} is not SHA-256 pinned")
if lock["firecracker"]["version"] != "1.16.1":
    raise SystemExit("Firecracker version drift")
if lock["guestKernel"]["version"] != "6.1.177":
    raise SystemExit("kernel version drift")

manifest = json.loads(pathlib.Path("guest/v0.7.2/image-manifest-amd64.json").read_text(encoding="utf-8"))
if manifest["architecture"] != "amd64" or manifest["runtimes"]["claude_code"]["platform"] != "linux-x64":
    raise SystemExit("amd64 guest manifest drift")

builder = pathlib.Path("scripts/build-guest-image.sh").read_text(encoding="utf-8")
if lock["guestBase"]["sha256"] not in builder or "__AMPULE_" in builder:
    raise SystemExit("guest build does not use the authoritative base lock")
PY

grep -Fq 'AMPULE_MODEL_RELAY_REQUIRE_HTTPS_UPSTREAMS=true' deploy/aws/runtime/ampule-model-relay.service
grep -Fq 'AMPULE_REQUIRE_REMOTE_CHECKPOINTS=true' deploy/aws/runtime/ampule-node-agent.service
grep -Fq 'AMPULE_FIRECRACKER_LAUNCHER=jailer' deploy/aws/runtime/ampule-node-agent.service
grep -Fq 'AMPULE_RETAIN_ATTEMPT_LOGS=false' deploy/aws/runtime/ampule-node-agent.service
grep -Fq 'Group=ampule-relay-control' deploy/aws/runtime/ampule-model-relay.service
grep -Fq 'SupplementaryGroups=ampule-relay' deploy/aws/runtime/ampule-model-relay.service
grep -Fq 'SupplementaryGroups=kvm ampule-relay-control' deploy/aws/runtime/ampule-node-agent.service
if grep -Eq '^SupplementaryGroups=.*ampule-relay([[:space:]]|$)' deploy/aws/runtime/ampule-node-agent.service; then
	echo 'node agent can read model credential files' >&2
	exit 1
fi
grep -Fq 'KVM_GET_API_VERSION did not return 12' deploy/aws/runtime/ampule-preflight
grep -Fq 'cgroup.kill' cmd/jailer-helper/helper_linux.go
grep -Fq 'RESOLVE_BENEATH' cmd/jailer-helper/helper_linux.go

test_guest=$(mktemp /tmp/ampule-guest-existing.XXXXXX)
printf 'intentionally wrong guest bytes' >"$test_guest"
if AMPULE_GUEST_ARCHITECTURE=arm64 \
	AMPULE_GUEST_SOURCE="$repo_root/guest/v0.7.2" \
	AMPULE_GUEST_IMAGE_OUTPUT="$test_guest" \
	AMPULE_EXPECTED_GUEST_IMAGE_SHA256=0000000000000000000000000000000000000000000000000000000000000000 \
	bash scripts/build-guest-image.sh >/dev/null 2>&1; then
	echo 'guest builder blessed an existing image with the wrong digest' >&2
	exit 1
fi

echo 'Ampule AWS execution-host package static verification passed'

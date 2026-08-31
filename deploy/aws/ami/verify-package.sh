#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
cd "$repo_root"

package_tmp=$(mktemp -d /tmp/ampule-aws-package.XXXXXX)
export AMPULE_PACKAGE_TMP="$package_tmp"
trap 'rm -rf "$package_tmp"' EXIT HUP INT TERM

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o "$package_tmp/node-agent-linux-amd64" ./cmd/node-agent
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o "$package_tmp/model-relay-linux-amd64" ./cmd/model-relay
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o "$package_tmp/jailer-helper-linux-amd64" ./cmd/jailer-helper
# Metadata generation cares about the exact guest bytes, not their size or
# filesystem semantics. Reuse the pinned manifest as a small deterministic
# fixture so this static gate does not manufacture a 1+ GiB guest image.
cp guest/v0.7.3/image-manifest-amd64.json "$package_tmp/execution-plane-ubuntu-v0.7.3-amd64.ext4"
SOURCE_DATE_EPOCH=0 python3 deploy/aws/ami/generate-release-metadata.py \
	--artifact-dir "$package_tmp" \
	--source-revision 0000000000000000000000000000000000000000
(cd "$package_tmp" && sha256sum -c SHA256SUMS >/dev/null)
metadata_before=$(sha256sum "$package_tmp/SHA256SUMS" "$package_tmp/sbom.spdx.json" "$package_tmp/provenance.intoto.json")
SOURCE_DATE_EPOCH=0 python3 deploy/aws/ami/generate-release-metadata.py \
	--artifact-dir "$package_tmp" \
	--source-revision 0000000000000000000000000000000000000000
metadata_after=$(sha256sum "$package_tmp/SHA256SUMS" "$package_tmp/sbom.spdx.json" "$package_tmp/provenance.intoto.json")
[ "$metadata_before" = "$metadata_after" ] || {
	echo 'release metadata is not reproducible with SOURCE_DATE_EPOCH' >&2
	exit 1
}

bash -n scripts/build-guest-image.sh deploy/aws/ami/install-execution-host.sh deploy/aws/ami/verify-package.sh
sh -n deploy/aws/runtime/ampule-aws-bootstrap deploy/aws/runtime/ampule-preflight deploy/aws/runtime/ampule-network-setup

python3 - <<'PY'
import ast, json, pathlib, re

for path in (
    pathlib.Path("deploy/aws/runtime/ampule-model-credentials"),
    pathlib.Path("deploy/aws/ami/generate-release-metadata.py"),
):
    ast.parse(path.read_text(encoding="utf-8"), filename=str(path))

release = pathlib.Path(__import__("os").environ["AMPULE_PACKAGE_TMP"])
checksums = release.joinpath("SHA256SUMS").read_text(encoding="utf-8").splitlines()
if len(checksums) != 4:
    raise SystemExit("release checksum inventory must contain exactly four inputs")
sbom = json.loads(release.joinpath("sbom.spdx.json").read_text(encoding="utf-8"))
provenance = json.loads(release.joinpath("provenance.intoto.json").read_text(encoding="utf-8"))
if sbom.get("spdxVersion") != "SPDX-2.3" or len(sbom.get("files", [])) != 4:
    raise SystemExit("release SPDX inventory is incomplete")
if provenance.get("predicateType") != "https://slsa.dev/provenance/v1" or len(provenance.get("subject", [])) != 4:
    raise SystemExit("release provenance inventory is incomplete")

lock = json.loads(pathlib.Path("deploy/aws/ami/artifacts.lock.json").read_text(encoding="utf-8"))
for section in ("firecracker", "guestKernel", "guestBase"):
    digest = lock[section]["sha256"]
    if not re.fullmatch(r"[a-f0-9]{64}", digest):
        raise SystemExit(f"{section} is not SHA-256 pinned")
if lock["firecracker"]["version"] != "1.16.1":
    raise SystemExit("Firecracker version drift")
if lock["guestKernel"]["version"] != "6.1.177":
    raise SystemExit("kernel version drift")

manifest = json.loads(pathlib.Path("guest/v0.7.3/image-manifest-amd64.json").read_text(encoding="utf-8"))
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
grep -Fq 'persistent member of the kvm group' deploy/aws/runtime/ampule-preflight
grep -Fq 'usermod -a -G kvm,ampule-relay-control ampule-node' deploy/aws/ami/install-execution-host.sh
grep -Fq 'install -d -o root -g ampule-relay -m 0750 /run/ampule/model-credentials' deploy/aws/runtime/ampule-aws-bootstrap
grep -Fq 'install -d -o ampule-relay -g ampule-relay-control -m 0750 /run/ampule/relay-control' deploy/aws/runtime/ampule-aws-bootstrap
grep -Fq 'RuntimeDirectory=ampule' deploy/aws/runtime/ampule-aws-bootstrap.service
grep -Fq 'RuntimeDirectoryPreserve=yes' deploy/aws/runtime/ampule-aws-bootstrap.service
grep -Fq 'ReadWritePaths=/run/ampule' deploy/aws/runtime/ampule-aws-bootstrap.service
grep -Fq 'ReadWritePaths=/run/ampule/model-credentials' deploy/aws/runtime/ampule-model-credentials.service
grep -Fq 'ReadWritePaths=/run/ampule/relay-control' deploy/aws/runtime/ampule-model-relay.service
grep -Fq 'ReadWritePaths=/sys/fs/cgroup' deploy/aws/runtime/ampule-preflight.service
if grep -Fq 'ReadWritePaths=/sys/fs/cgroup/ampule' deploy/aws/runtime/ampule-preflight.service; then
	echo 'preflight requires a cgroup path that it has not created yet' >&2
	exit 1
fi
grep -Fq 'AMPULE_MODEL_RELAY_CONTROL_SOCKET=/run/ampule/relay-control/model-relay.sock' deploy/aws/runtime/ampule-model-relay.service
grep -Fq 'AMPULE_MODEL_RELAY_CONTROL_SOCKET=/run/ampule/relay-control/model-relay.sock' deploy/aws/runtime/ampule-node-agent.service
grep -Fq 'ampule-jailer-helper reconcile' deploy/aws/runtime/ampule-jailer-helper.sudoers
grep -Fq 'reconcileJailerStartup(ctx, a.config, runJailerHelper)' internal/nodeagent/agent.go
grep -Fq 'cgroup.kill' cmd/jailer-helper/helper_linux.go
grep -Fq 'RESOLVE_BENEATH' cmd/jailer-helper/helper_linux.go
if grep -Fq 'secretsmanager:GetSecretValue' deploy/terraform/modules/execution-pool/main.tf; then
	echo 'shared execution-host profile can read model credentials' >&2
	exit 1
fi
grep -Fq 'model_credential_secret_access = false' deploy/terraform/modules/execution-pool/outputs.tf

grep -Eq 'ssh_interface[[:space:]]*=[[:space:]]*"session_manager"' deploy/aws/ami/execution-host.pkr.hcl
grep -Eq 'iam_instance_profile[[:space:]]*=[[:space:]]*var.builder_iam_instance_profile' deploy/aws/ami/execution-host.pkr.hcl
grep -Eq 'associate_public_ip_address[[:space:]]*=[[:space:]]*false' deploy/aws/ami/execution-host.pkr.hcl

test_guest="$package_tmp/wrong-existing-guest"
printf 'intentionally wrong guest bytes' >"$test_guest"
if AMPULE_GUEST_ARCHITECTURE=arm64 \
	AMPULE_GUEST_SOURCE="$repo_root/guest/v0.7.3" \
	AMPULE_GUEST_IMAGE_OUTPUT="$test_guest" \
	AMPULE_EXPECTED_GUEST_IMAGE_SHA256=0000000000000000000000000000000000000000000000000000000000000000 \
	bash scripts/build-guest-image.sh >/dev/null 2>&1; then
	echo 'guest builder blessed an existing image with the wrong digest' >&2
	exit 1
fi

echo 'Ampule AWS execution-host package static verification passed'

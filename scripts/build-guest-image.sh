#!/usr/bin/env bash
set -euo pipefail

# Run inside the outer Lima Linux VM. The immutable base image is never mounted
# writable; Ampule always builds a versioned copy.
lab_root="${MICROVM_LAB_ROOT:-$HOME/microvm-lab}"
host_arch=$(uname -m)
case "${AMPULE_GUEST_ARCHITECTURE:-$host_arch}" in
	aarch64|arm64)
		guest_architecture=arm64
		node_architecture=arm64
		claude_platform=linux-arm64
		source_image="${AMPULE_GUEST_BASE_IMAGE:-$lab_root/artifacts/ubuntu-24.04.ext4}"
		expected_base_sha256=45d1f6563924279cd2b074c0e0a7b3134d11800c24e72a92c8d40b4c3c142c41
		base_format=ext4
		default_target="$lab_root/images/execution-plane-ubuntu-v0.7.3.ext4"
		manifest_name=image-manifest.json
		;;
	x86_64|amd64)
		guest_architecture=amd64
		node_architecture=x64
		claude_platform=linux-x64
		source_image="${AMPULE_GUEST_BASE_IMAGE:-$lab_root/artifacts/ubuntu-24.04-x86_64.squashfs}"
		expected_base_sha256=2ee9cfdea73468b2fa9cd772cc3a70e89beeb78195ab3f0bad225a2368ef6b08
		base_format=squashfs
		default_target="$lab_root/images/execution-plane-ubuntu-v0.7.3-amd64.ext4"
		manifest_name=image-manifest-amd64.json
		;;
	*)
		echo "unsupported guest architecture: ${AMPULE_GUEST_ARCHITECTURE:-$host_arch}" >&2
		exit 1
		;;
esac
target_image="${AMPULE_GUEST_IMAGE_OUTPUT:-$default_target}"
target_manifest="${AMPULE_GUEST_IMAGE_MANIFEST_PATH:-${target_image}.manifest.json}"
expected_guest_image_sha256="${AMPULE_EXPECTED_GUEST_IMAGE_SHA256:-}"
guest_source="${AMPULE_GUEST_SOURCE:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/guest/v0.7.3}"
guest_manifest="$guest_source/$manifest_name"
download_dir="$lab_root/downloads"
mount_dir=/mnt/ampule-guest-v0.7.3-build
target_image_size=2G
node_version=22.23.2
node_archive="node-v${node_version}-linux-${node_architecture}.tar.xz"
node_url="https://nodejs.org/dist/v${node_version}/${node_archive}"
case "$guest_architecture" in
	arm64) node_sha256=fff4078c5def658577f92c88db7db3bc0072924bfb93fe52c1e744a54e94abb8 ;;
	amd64) node_sha256=d60acfe00a2932254bb0ad20e01b0d74397a0875595de719654b214f4b03f307 ;;
esac
pi_version=0.84.1
pi_package=@earendil-works/pi-coding-agent
pi_archive="pi-coding-agent-${pi_version}.tgz"
pi_url="https://registry.npmjs.org/@earendil-works/pi-coding-agent/-/${pi_archive}"
pi_sha512=9dc02a16b1be8b26ee3c63a1322668107904cd3a49833de0b980f7da90fe33bb9c73459e1e66ae3fac1aeeac0ff15fca5afb190d535ae571ac759edf902ef0ec
claude_version=2.1.227
claude_release_root="https://downloads.claude.ai/claude-code-releases/${claude_version}"
claude_manifest="claude-code-${claude_version}-manifest.json"
claude_manifest_url="${claude_release_root}/manifest.json"
claude_manifest_sha256=c2dd1acacfebef127fb433117aa9b6a52fbe7e378ac494740a3c274eb35f8132
claude_binary="claude-code-${claude_version}-${claude_platform}"
claude_binary_url="${claude_release_root}/${claude_platform}/claude"
case "$guest_architecture" in
	arm64) claude_binary_sha256=db47335532cbcab67a4b3ab16d8f3f77976bf85d53c7d79f8296538aa22bfce6 ;;
	amd64) claude_binary_sha256=6832dc3f1797b890b71116e5f2dbbf9a83fd3d0498c235b4b0f9cd0e6e499ad6 ;;
esac
ampule_uid=10001
ampule_gid=10001
mounted=false
created=false
claude_version_probe=

cleanup() {
	exit_code=$?
	if [ -n "$claude_version_probe" ]; then
		rm -f "$claude_version_probe"
	fi
	if [ "$mounted" = true ]; then
		sudo umount "$mount_dir" 2>/dev/null || true
	fi
	if [ "$exit_code" -ne 0 ] && [ "$created" = true ]; then
		rm -f "$target_image"
	fi
}
trap cleanup EXIT

[ -f "$guest_manifest" ] || {
	echo "missing required file: $guest_manifest" >&2
	exit 1
}
mkdir -p "$(dirname "$target_image")" "$(dirname "$target_manifest")" "$download_dir"

# The manifest is a host-side compatibility sidecar. Refresh it even when the
# immutable image is already present, without requiring the original base or
# package downloads to remain on the node.
if [ -e "$target_image" ]; then
	actual_existing_sha256=$(sha256sum "$target_image" | awk '{print $1}')
	if [ -n "$expected_guest_image_sha256" ] && [ "$actual_existing_sha256" != "$expected_guest_image_sha256" ]; then
		echo "existing guest image checksum mismatch: $actual_existing_sha256" >&2
		exit 1
	fi
	install -m 0644 "$guest_manifest" "$target_manifest"
	printf 'guest image already exists\npath=%s\nmanifest=%s\nsha256=%s\n' \
		"$target_image" "$target_manifest" "$actual_existing_sha256"
	exit 0
fi

for path in "$source_image" \
	"$guest_source/execution-plane-supervisor" \
	"$guest_source/execution-plane-supervisor.service" \
	"$guest_source/ampule-network-setup" \
	"$guest_source/ampule-network.service" \
	"$guest_source/workspace.mount"; do
	[ -f "$path" ] || { echo "missing required file: $path" >&2; exit 1; }
done

actual_sha256=$(sha256sum "$source_image" | awk '{print $1}')
[ "$actual_sha256" = "$expected_base_sha256" ] || {
	echo "base checksum mismatch: $actual_sha256" >&2
	exit 1
}
download_and_verify() {
	url=$1
	destination=$2
	digest_command=$3
	expected_digest=$4

	if [ -f "$destination" ] && ! printf '%s  %s\n' "$expected_digest" "$destination" | "$digest_command" -c - >/dev/null 2>&1; then
		echo "cached download checksum mismatch: $destination" >&2
		rm -f "$destination"
	fi
	if [ ! -f "$destination" ]; then
		curl --fail --location --retry 3 --output "${destination}.partial" "$url"
		mv "${destination}.partial" "$destination"
	fi
	printf '%s  %s\n' "$expected_digest" "$destination" | "$digest_command" -c -
}

download_and_verify "$node_url" "$download_dir/$node_archive" sha256sum "$node_sha256"
download_and_verify "$pi_url" "$download_dir/$pi_archive" sha512sum "$pi_sha512"
download_and_verify "$claude_manifest_url" "$download_dir/$claude_manifest" sha256sum "$claude_manifest_sha256"

# The manifest is itself pinned above, and must agree with the separately
# pinned release, platform, binary filename, and checksum before downloading
# the 300 MB executable. This catches URL/layout drift as well as corruption.
manifest_values=$(python3 -c '
import json, sys
with open(sys.argv[1], encoding="utf-8") as source:
    manifest = json.load(source)
platform = manifest["platforms"][sys.argv[2]]
print(manifest["version"], platform["binary"], platform["checksum"])
' "$download_dir/$claude_manifest" "$claude_platform")
[ "$manifest_values" = "$claude_version claude $claude_binary_sha256" ] || {
	echo "Claude Code manifest contents mismatch: $manifest_values" >&2
	exit 1
}
download_and_verify "$claude_binary_url" "$download_dir/$claude_binary" sha256sum "$claude_binary_sha256"

# The downloaded artifact is deliberately cached without executable mode.
# Run a short-lived executable copy on the outer Linux host to verify the
# release identity. Runtime validation happens in the real Firecracker smoke;
# an incomplete filesystem chroot is not representative of a booted guest.
claude_version_probe=$(mktemp "$download_dir/.claude-version-probe.XXXXXX")
install -m 0755 "$download_dir/$claude_binary" "$claude_version_probe"
actual_claude_version=$("$claude_version_probe" --version)
[ "$actual_claude_version" = "$claude_version (Claude Code)" ] || {
	echo "Claude Code version mismatch: $actual_claude_version" >&2
	exit 1
}
rm -f "$claude_version_probe"
claude_version_probe=

case "$base_format" in
	ext4)
	cp --reflink=auto --sparse=always "$source_image" "$target_image"
	created=true
	truncate --size "$target_image_size" "$target_image"
	set +e
	sudo e2fsck -f -y "$target_image"
	fsck_exit=$?
	set -e
	[ "$fsck_exit" -le 1 ] || exit "$fsck_exit"
	sudo resize2fs "$target_image"
	sudo tune2fs -U random -L ampule-v0.7.3 "$target_image"
	;;
	squashfs)
	truncate --size "$target_image_size" "$target_image"
	created=true
	sudo mkfs.ext4 -F -L ampule-v0.7.3 "$target_image"
	;;
esac
sudo mkdir -p "$mount_dir"
sudo mount -t ext4 -o loop,rw "$target_image" "$mount_dir"
mounted=true

if [ "$base_format" = squashfs ]; then
	command -v unsquashfs >/dev/null || {
		echo "unsquashfs is required to build the amd64 guest image" >&2
		exit 1
	}
	sudo unsquashfs -f -d "$mount_dir" "$source_image"
fi

sudo install -d -m 0755 "$mount_dir/etc/ampule" "$mount_dir/usr/local" "$mount_dir/workspace"
sudo tar -xJf "$download_dir/$node_archive" --strip-components=1 -C "$mount_dir/usr/local"
sudo install -m 0755 "$download_dir/$claude_binary" "$mount_dir/usr/local/bin/claude"

# A fixed UID/GID keeps workspace ownership valid across disposable microVMs
# and future guest image versions. Agent workloads never run as root.
sudo chroot "$mount_dir" /usr/sbin/groupadd --gid "$ampule_gid" ampule
sudo chroot "$mount_dir" /usr/sbin/useradd \
	--uid "$ampule_uid" --gid "$ampule_gid" --no-create-home \
	--home-dir /workspace --shell /usr/sbin/nologin ampule

# Run the npm bundled with the pinned Node distribution. The package tarball and
# its checksum are pinned above; npm-shrinkwrap.json pins Pi's dependency graph.
# Guest image builds never execute package lifecycle scripts.
sudo env \
	PATH="$mount_dir/usr/local/bin:/usr/bin:/bin" \
	npm_config_cache=/tmp/ampule-npm-cache \
	"$mount_dir/usr/local/bin/node" \
	"$mount_dir/usr/local/lib/node_modules/npm/bin/npm-cli.js" \
	install --global --prefix "$mount_dir/usr/local" \
	--ignore-scripts --omit=dev --no-audit --no-fund \
	"$download_dir/$pi_archive"

sudo install -m 0644 "$guest_manifest" "$mount_dir/etc/ampule/image-manifest.json"
sudo install -m 0755 "$guest_source/execution-plane-supervisor" "$mount_dir/usr/local/bin/execution-plane-supervisor"
sudo install -m 0644 "$guest_source/execution-plane-supervisor.service" "$mount_dir/etc/systemd/system/execution-plane-supervisor.service"
sudo install -m 0755 "$guest_source/ampule-network-setup" "$mount_dir/usr/local/bin/ampule-network-setup"
sudo install -m 0644 "$guest_source/ampule-network.service" "$mount_dir/etc/systemd/system/ampule-network.service"
sudo install -m 0644 "$guest_source/workspace.mount" "$mount_dir/etc/systemd/system/workspace.mount"
sudo install -d -m 0755 "$mount_dir/etc/systemd/system/multi-user.target.wants"
sudo ln -s ../execution-plane-supervisor.service "$mount_dir/etc/systemd/system/multi-user.target.wants/execution-plane-supervisor.service"
sudo ln -s ../ampule-network.service "$mount_dir/etc/systemd/system/multi-user.target.wants/ampule-network.service"
sudo ln -s ../workspace.mount "$mount_dir/etc/systemd/system/multi-user.target.wants/workspace.mount"

actual_node_version=$(sudo chroot "$mount_dir" /usr/local/bin/node --version)
[ "$actual_node_version" = "v$node_version" ] || {
	echo "Node.js version mismatch: $actual_node_version" >&2
	exit 1
}
actual_pi_version=$(sudo chroot "$mount_dir" /usr/local/bin/node -p \
	"require('/usr/local/lib/node_modules/${pi_package}/package.json').version")
[ "$actual_pi_version" = "$pi_version" ] || {
	echo "Pi version mismatch: $actual_pi_version" >&2
	exit 1
}
[ -x "$mount_dir/usr/local/bin/pi" ] || {
	echo "Pi executable missing: /usr/local/bin/pi" >&2
	exit 1
}
sudo chroot "$mount_dir" /usr/local/bin/pi --version | grep -Fx "$pi_version"
printf '%s  %s\n' "$claude_binary_sha256" "$mount_dir/usr/local/bin/claude" | sha256sum -c -
actual_ampule_identity=$(sudo chroot "$mount_dir" /usr/bin/id -u ampule):$(sudo chroot "$mount_dir" /usr/bin/id -g ampule)
[ "$actual_ampule_identity" = "$ampule_uid:$ampule_gid" ] || {
	echo "Ampule guest user identity mismatch: $actual_ampule_identity" >&2
	exit 1
}
sync
sudo umount "$mount_dir"
mounted=false
sudo e2fsck -f -n "$target_image"
install -m 0644 "$guest_manifest" "$target_manifest"

actual_guest_image_sha256=$(sha256sum "$target_image" | awk '{print $1}')
if [ -n "$expected_guest_image_sha256" ] && [ "$actual_guest_image_sha256" != "$expected_guest_image_sha256" ]; then
	echo "built guest image checksum mismatch: $actual_guest_image_sha256" >&2
	exit 1
fi

printf 'path=%s\nmanifest=%s\nsha256=%s\n' "$target_image" "$target_manifest" "$actual_guest_image_sha256"

#!/usr/bin/env bash
set -euo pipefail

# Run inside the outer Lima Linux VM. The immutable base image is never mounted
# writable; Ampule always builds a versioned copy.
lab_root="${MICROVM_LAB_ROOT:-$HOME/microvm-lab}"
source_image="$lab_root/artifacts/ubuntu-24.04.ext4"
target_image="$lab_root/images/execution-plane-ubuntu-v0.6.2.ext4"
guest_source="${AMPULE_GUEST_SOURCE:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/guest/v0.6.2}"
download_dir="$lab_root/downloads"
mount_dir=/mnt/ampule-guest-v0.6.2-build
expected_base_sha256=45d1f6563924279cd2b074c0e0a7b3134d11800c24e72a92c8d40b4c3c142c41
node_version=22.23.2
node_archive="node-v${node_version}-linux-arm64.tar.xz"
node_url="https://nodejs.org/dist/v${node_version}/${node_archive}"
node_sha256=fff4078c5def658577f92c88db7db3bc0072924bfb93fe52c1e744a54e94abb8
pi_version=0.84.1
pi_package=@earendil-works/pi-coding-agent
pi_archive="pi-coding-agent-${pi_version}.tgz"
pi_url="https://registry.npmjs.org/@earendil-works/pi-coding-agent/-/${pi_archive}"
pi_sha512=9dc02a16b1be8b26ee3c63a1322668107904cd3a49833de0b980f7da90fe33bb9c73459e1e66ae3fac1aeeac0ff15fca5afb190d535ae571ac759edf902ef0ec
mounted=false
created=false

cleanup() {
	exit_code=$?
	if [ "$mounted" = true ]; then
		sudo umount "$mount_dir" 2>/dev/null || true
	fi
	if [ "$exit_code" -ne 0 ] && [ "$created" = true ]; then
		rm -f "$target_image"
	fi
}
trap cleanup EXIT

for path in "$source_image" "$guest_source/image-manifest.json" \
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
if [ -e "$target_image" ]; then
	printf 'guest image already exists\npath=%s\nsha256=%s\n' \
		"$target_image" "$(sha256sum "$target_image" | awk '{print $1}')"
	exit 0
fi

mkdir -p "$(dirname "$target_image")" "$download_dir"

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

cp --reflink=auto --sparse=always "$source_image" "$target_image"
created=true
set +e
sudo e2fsck -f -y "$target_image"
fsck_exit=$?
set -e
[ "$fsck_exit" -le 1 ] || exit "$fsck_exit"
sudo tune2fs -U random -L ampule-v0.6.2 "$target_image"
sudo mkdir -p "$mount_dir"
sudo mount -t ext4 -o loop,rw "$target_image" "$mount_dir"
mounted=true

sudo install -d -m 0755 "$mount_dir/etc/ampule" "$mount_dir/usr/local" "$mount_dir/workspace"
sudo tar -xJf "$download_dir/$node_archive" --strip-components=1 -C "$mount_dir/usr/local"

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

sudo install -m 0644 "$guest_source/image-manifest.json" "$mount_dir/etc/ampule/image-manifest.json"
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
sync
sudo umount "$mount_dir"
mounted=false
sudo e2fsck -f -n "$target_image"

printf 'path=%s\nsha256=%s\n' "$target_image" "$(sha256sum "$target_image" | awk '{print $1}')"

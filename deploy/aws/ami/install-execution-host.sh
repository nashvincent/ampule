#!/usr/bin/env bash
set -euo pipefail

release_dir=/tmp/ampule-release
runtime_dir=/tmp/ampule-runtime
lock_path=/tmp/ampule-artifacts.lock.json

required_digest() {
	name=$1
	value=$2
	case "$value" in
		????????????????????????????????????????????????????????????????) ;;
		*) echo "$name must be an exact SHA-256 digest" >&2; exit 1 ;;
	esac
}

required_digest AMPULE_NODE_AGENT_SHA256 "${AMPULE_NODE_AGENT_SHA256:-}"
required_digest AMPULE_MODEL_RELAY_SHA256 "${AMPULE_MODEL_RELAY_SHA256:-}"
required_digest AMPULE_JAILER_HELPER_SHA256 "${AMPULE_JAILER_HELPER_SHA256:-}"
required_digest AMPULE_GUEST_IMAGE_SHA256 "${AMPULE_GUEST_IMAGE_SHA256:-}"

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends \
	ca-certificates curl e2fsprogs iproute2 iptables jq python3 python3-boto3 sudo util-linux

artifact_value() {
	jq -er "$1" "$lock_path"
}
firecracker_url=$(artifact_value '.firecracker.url')
firecracker_sha256=$(artifact_value '.firecracker.sha256')
kernel_url=$(artifact_value '.guestKernel.url')
kernel_sha256=$(artifact_value '.guestKernel.sha256')

install_verified() {
	source=$1
	digest=$2
	destination=$3
	mode=$4
	printf '%s  %s\n' "$digest" "$source" | sha256sum -c -
	install -m "$mode" "$source" "$destination"
}

install_verified "$release_dir/node-agent-linux-amd64" "$AMPULE_NODE_AGENT_SHA256" /usr/local/bin/ampule-node-agent 0755
install_verified "$release_dir/model-relay-linux-amd64" "$AMPULE_MODEL_RELAY_SHA256" /usr/local/bin/ampule-model-relay 0755
install_verified "$release_dir/jailer-helper-linux-amd64" "$AMPULE_JAILER_HELPER_SHA256" /usr/local/libexec/ampule-jailer-helper 0755

download_dir=$(mktemp -d /tmp/ampule-upstream.XXXXXX)
curl --fail --location --retry 3 --output "$download_dir/firecracker.tgz" "$firecracker_url"
printf '%s  %s\n' "$firecracker_sha256" "$download_dir/firecracker.tgz" | sha256sum -c -
tar -xzf "$download_dir/firecracker.tgz" -C "$download_dir"
firecracker_binary=$(find "$download_dir" -type f -name 'firecracker-v1.16.1-x86_64' -print -quit)
jailer_binary=$(find "$download_dir" -type f -name 'jailer-v1.16.1-x86_64' -print -quit)
[ -n "$firecracker_binary" ] && [ -n "$jailer_binary" ] || {
	echo "Firecracker release archive did not contain the pinned binaries" >&2
	exit 1
}
install -m 0755 "$firecracker_binary" /usr/local/bin/firecracker
install -m 0755 "$jailer_binary" /usr/local/bin/jailer

install -d -m 0750 /opt/ampule/artifacts
curl --fail --location --retry 3 --output "$download_dir/vmlinux-6.1.177" "$kernel_url"
install_verified "$download_dir/vmlinux-6.1.177" "$kernel_sha256" /opt/ampule/artifacts/vmlinux-6.1.177 0640
install_verified "$release_dir/execution-plane-ubuntu-v0.7.2-amd64.ext4" "$AMPULE_GUEST_IMAGE_SHA256" /opt/ampule/artifacts/execution-plane-ubuntu-v0.7.2-amd64.ext4 0640
install -m 0640 /tmp/ampule-guest-image-manifest.json /opt/ampule/artifacts/execution-plane-ubuntu-v0.7.2-amd64.ext4.manifest.json
install -m 0644 "$lock_path" /opt/ampule/artifacts/artifacts.lock.json

getent group ampule-vm >/dev/null || groupadd --gid 10003 ampule-vm
getent group ampule-relay >/dev/null || groupadd --gid 10004 ampule-relay
getent group ampule-relay-control >/dev/null || groupadd --gid 10005 ampule-relay-control
getent group kvm >/dev/null || groupadd --system kvm
id ampule-node >/dev/null 2>&1 || useradd --uid 10002 --gid ampule-vm --no-create-home --home-dir /var/lib/ampule --shell /usr/sbin/nologin ampule-node
id ampule-vm >/dev/null 2>&1 || useradd --uid 10003 --gid ampule-vm --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin ampule-vm
id ampule-relay >/dev/null 2>&1 || useradd --uid 10004 --gid ampule-relay-control --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin ampule-relay
usermod -a -G ampule-relay ampule-relay
usermod -a -G kvm,ampule-relay-control ampule-node

chown -R root:ampule-vm /opt/ampule/artifacts
chmod 0750 /opt/ampule/artifacts
find /opt/ampule/artifacts -type f -exec chmod 0640 {} +
install -d -o ampule-node -g ampule-vm -m 2770 /var/lib/ampule
install -d -o root -g ampule-vm -m 0750 /srv/ampule/jailer /srv/ampule/jailer/firecracker
install -d -o root -g root -m 0755 /etc/ampule /usr/local/libexec

install -o root -g root -m 0440 "$runtime_dir/ampule-jailer-helper.sudoers" /etc/sudoers.d/ampule-jailer-helper
visudo --check --file=/etc/sudoers.d/ampule-jailer-helper

for executable in ampule-aws-bootstrap ampule-model-credentials ampule-preflight ampule-network-setup; do
	install -o root -g root -m 0755 "$runtime_dir/$executable" "/usr/local/libexec/$executable"
done
for unit in "$runtime_dir"/*.service; do
	install -o root -g root -m 0644 "$unit" "/etc/systemd/system/$(basename "$unit")"
done

install -o root -g root -m 0644 "$runtime_dir/node.env.example" /etc/ampule/node.env.example
install -o root -g root -m 0644 "$runtime_dir/model-routes.example.json" /etc/ampule/model-routes.example.json
install -o root -g root -m 0644 "$runtime_dir/model-credential-secrets.example.json" /etc/ampule/model-credential-secrets.example.json
install -o root -g root -m 0644 "$runtime_dir/pi-models.example.json" /etc/ampule/pi-models.example.json

systemctl daemon-reload
systemctl enable ampule-aws-bootstrap.service ampule-network.service ampule-model-credentials.service ampule-model-relay.service ampule-node-agent.service

# The AMI remains secretless and inert until launch-time configuration creates
# the four required /etc/ampule files. Never start the services during image build.
systemctl disable --now apport.service 2>/dev/null || true
swapoff --all
sed -i.bak '/[[:space:]]swap[[:space:]]/d' /etc/fstab

/usr/local/bin/firecracker --version | grep -F 'Firecracker v1.16.1'
/usr/local/bin/jailer --version | grep -F 'Jailer v1.16.1'
sha256sum /usr/local/bin/ampule-node-agent /usr/local/bin/ampule-model-relay /usr/local/libexec/ampule-jailer-helper \
	/opt/ampule/artifacts/vmlinux-6.1.177 /opt/ampule/artifacts/execution-plane-ubuntu-v0.7.2-amd64.ext4 \
	> /opt/ampule/artifacts/installed.sha256

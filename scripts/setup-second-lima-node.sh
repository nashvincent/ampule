#!/bin/sh
set -eu

source_instance=${LIMA_INSTANCE:-firecracker-lab}
second_instance=${SECOND_LIMA_INSTANCE:-firecracker-lab-b}
source_node_id=${AMPULE_SOURCE_NODE_ID:-local-lima}
second_node_id=${AMPULE_SECOND_NODE_ID:-local-lima-b}
second_data_dir=${AMPULE_SECOND_DATA_DIR:-/var/lib/ampule-b}
kube_context=${KUBE_CONTEXT:-rancher-desktop}
namespace=${NAMESPACE:-ampule-system}
kubectl_bin=${KUBECTL:-kubectl}
unit=ampule-node-agent.service
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
node_binary=$repo_root/bin/node-agent-linux-arm64
guest_image=/home/nashvincent.guest/microvm-lab/images/execution-plane-ubuntu-v0.7.3.ext4
source_needs_restore=false
temporary_dropin=

for command in limactl jq openssl "$kubectl_bin"; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done
"$repo_root/scripts/require-local-context.sh" "$kube_context" "$kubectl_bin"
[ -x "$node_binary" ] || {
	echo "missing node binary: run make node-build first" >&2
	exit 1
}

instance_exists() {
	name=$1
	limactl list --json 2>/dev/null | jq -e --arg name "$name" 'select(.name == $name)' >/dev/null
}

instance_running() {
	name=$1
	limactl list --json 2>/dev/null | jq -e --arg name "$name" 'select(.name == $name and .status == "Running")' >/dev/null
}

restore_source() {
	status=$?
	restore_failed=false
	trap - EXIT HUP INT TERM
	if [ -n "$temporary_dropin" ]; then
		rm -f -- "$temporary_dropin"
	fi
	if [ "$source_needs_restore" = true ]; then
		limactl start "$source_instance" >/dev/null 2>&1 || restore_failed=true
		limactl shell "$source_instance" -- sudo systemctl enable "$unit" >/dev/null 2>&1 || restore_failed=true
		limactl shell "$source_instance" -- sudo systemctl restart "$unit" >/dev/null 2>&1 || restore_failed=true
		limactl shell "$source_instance" -- systemctl is-active --quiet "$unit" >/dev/null 2>&1 || restore_failed=true
	fi
	if [ "$restore_failed" = true ]; then
		echo "node A could not be restored after second-node setup" >&2
		exit 1
	fi
	exit "$status"
}
trap restore_source EXIT HUP INT TERM

validate_node_id() {
	value=$1
	printf '%s\n' "$value" | grep -Eq '^[a-z0-9][a-z0-9-]{0,62}$' || {
		echo "invalid local execution node ID: $value" >&2
		exit 1
	}
}

[ "$source_instance" != "$second_instance" ] || {
	echo "source and second Lima instance names must differ" >&2
	exit 1
}
[ "$source_node_id" != "$second_node_id" ] || {
	echo "source and second node IDs must differ" >&2
	exit 1
}
validate_node_id "$source_node_id"
validate_node_id "$second_node_id"
printf '%s\n' "$second_data_dir" | grep -Eq '^/var/lib/ampule-[a-z0-9][a-z0-9-]*$' || {
	echo "second data directory must be a dedicated /var/lib/ampule-* path" >&2
	exit 1
}

instance_exists "$source_instance" || {
	echo "source Lima instance does not exist: $source_instance" >&2
	exit 1
}

echo "[1/4] fencing both execution-node services before cloning or reconfiguration"
if instance_exists "$second_instance" && instance_running "$second_instance"; then
	limactl shell "$second_instance" -- sudo systemctl disable --now "$unit" >/dev/null 2>&1 || true
	limactl stop "$second_instance" >/dev/null
fi
limactl start "$source_instance" >/dev/null
limactl shell "$source_instance" -- sudo systemctl disable --now "$unit" >/dev/null
source_needs_restore=true
limactl stop "$source_instance" >/dev/null

echo "[2/4] ensuring the second Lima instance exists"
if ! instance_exists "$second_instance"; then
	limactl --tty=false clone "$source_instance" "$second_instance"
fi

# The source unit was disabled before its disk was cloned. Keep the source
# stopped while the second instance is first booted, so even an older existing
# clone cannot register as local-lima concurrently.
limactl start "$second_instance" >/dev/null
limactl shell "$second_instance" -- sudo systemctl disable --now "$unit" >/dev/null 2>&1 || true

# An existing clone may predate the active immutable guest version. A manifest
# without its exact image makes the node fail closed, but it also makes the
# two-node lab silently stale. Keep both node services fenced, synchronize the
# image atomically, and verify its digest before installing the new unit.
limactl start "$source_instance" >/dev/null
limactl shell "$source_instance" -- sudo test -s "$guest_image"
source_guest_digest=$(limactl shell "$source_instance" -- sudo sha256sum "$guest_image" | awk '{print $1}')
second_guest_digest=$(limactl shell "$second_instance" -- sudo sha256sum "$guest_image" 2>/dev/null | awk '{print $1}' || true)
if [ "$source_guest_digest" != "$second_guest_digest" ]; then
	echo "[2/4] synchronizing the immutable guest image to node B"
	limactl shell "$second_instance" -- sudo install -d -m 0755 "$(dirname "$guest_image")"
	limactl shell "$source_instance" -- sudo dd if="$guest_image" bs=4M status=none |
		limactl shell "$second_instance" -- sudo sh -c "umask 022; dd of='$guest_image.tmp' bs=4M conv=sparse status=none; sync '$guest_image.tmp'; mv -f '$guest_image.tmp' '$guest_image'"
	second_guest_digest=$(limactl shell "$second_instance" -- sudo sha256sum "$guest_image" | awk '{print $1}')
	[ "$source_guest_digest" = "$second_guest_digest" ] || {
		echo "node B guest image digest does not match node A" >&2
		exit 1
	}
fi

echo "[3/4] assigning an independent node identity and state directory"
limactl copy "$node_binary" "$second_instance:/tmp/ampule-node-agent"
limactl copy "$repo_root/deploy/lima/ampule-node-agent.service" "$second_instance:/tmp/ampule-node-agent.service"
limactl copy "$repo_root/guest/v0.7.3/image-manifest.json" "$second_instance:/tmp/ampule-guest-image-manifest.json"
limactl shell "$second_instance" -- sudo install -m 0755 /tmp/ampule-node-agent /usr/local/bin/ampule-node-agent
limactl shell "$second_instance" -- sudo install -m 0644 /tmp/ampule-node-agent.service /etc/systemd/system/ampule-node-agent.service
limactl shell "$second_instance" -- sudo install -d -m 0755 /home/nashvincent.guest/microvm-lab/images
limactl shell "$second_instance" -- sudo install -m 0644 /tmp/ampule-guest-image-manifest.json /home/nashvincent.guest/microvm-lab/images/execution-plane-ubuntu-v0.7.3.ext4.manifest.json
	"$kubectl_bin" --context "$kube_context" -n "$namespace" get secret ampule-node-auth -o jsonpath='{.data.bootstrap-secret}' |
	openssl base64 -d -A |
	limactl shell "$second_instance" -- sudo sh -c 'install -d -m 0700 /etc/ampule/credentials; umask 077; cat > /etc/ampule/credentials/node-bootstrap; chown root:root /etc/ampule/credentials/node-bootstrap; chmod 0600 /etc/ampule/credentials/node-bootstrap'
limactl shell "$second_instance" -- sudo test -s /etc/ampule/credentials/node-bootstrap
temporary_dropin=$(mktemp)
printf '%s\n' \
	'[Service]' \
	"Environment=AMPULE_NODE_ID=$second_node_id" \
	"Environment=AMPULE_DATA_DIR=$second_data_dir" \
	'StateDirectory=' \
	"StateDirectory=${second_data_dir#/var/lib/}" >"$temporary_dropin"
limactl copy "$temporary_dropin" "$second_instance:/tmp/ampule-second-node.conf"
limactl shell "$second_instance" -- sudo install -d -m 0755 /etc/systemd/system/ampule-node-agent.service.d
limactl shell "$second_instance" -- sudo install -m 0644 /tmp/ampule-second-node.conf /etc/systemd/system/ampule-node-agent.service.d/20-second-node.conf
limactl shell "$second_instance" -- sudo systemctl daemon-reload
limactl shell "$second_instance" -- sudo systemctl disable --now "$unit" >/dev/null

effective_unit=$(limactl shell "$second_instance" -- systemctl cat "$unit")
printf '%s\n' "$effective_unit" | grep -Fqx "Environment=AMPULE_NODE_ID=$second_node_id"
printf '%s\n' "$effective_unit" | grep -Fqx "Environment=AMPULE_DATA_DIR=$second_data_dir"
printf '%s\n' "$effective_unit" | grep -Fqx "StateDirectory=${second_data_dir#/var/lib/}"
if limactl shell "$second_instance" -- systemctl is-active --quiet "$unit"; then
	echo "second node agent unexpectedly remained active" >&2
	exit 1
fi

echo "[4/4] leaving node B stopped and restoring node A"
limactl stop "$second_instance" >/dev/null

echo "Ampule second Lima execution node prepared"
echo "node A: $source_instance / $source_node_id"
echo "node B: $second_instance / $second_node_id (stopped)"

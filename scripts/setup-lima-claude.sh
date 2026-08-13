#!/bin/sh
set -eu

lima_instance=${LIMA_INSTANCE:-firecracker-lab}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
remote_stage=/tmp/ampule-claude-setup

command -v limactl >/dev/null 2>&1 || {
	echo "missing required command: limactl" >&2
	exit 1
}

limactl shell "$lima_instance" -- mkdir -p "$remote_stage"
for relative_path in \
	deploy/lima/setup-host-only-network.sh \
	deploy/lima/ampule-host-only-network.service \
	deploy/lima/anthropic-mock.py \
	deploy/lima/ampule-claude-mock.service; do
	limactl copy "$repo_root/$relative_path" "$lima_instance:$remote_stage/$(basename "$relative_path")"
done

limactl shell "$lima_instance" -- sudo install -d -m 0755 /usr/local/libexec/ampule
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/setup-host-only-network.sh" /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/anthropic-mock.py" /usr/local/libexec/ampule/anthropic-mock
for unit in ampule-host-only-network.service ampule-claude-mock.service; do
	limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/$unit" "/etc/systemd/system/$unit"
done
limactl shell "$lima_instance" -- sudo systemctl daemon-reload
limactl shell "$lima_instance" -- sudo systemctl enable ampule-host-only-network.service ampule-claude-mock.service
limactl shell "$lima_instance" -- sudo /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo systemctl start ampule-host-only-network.service
limactl shell "$lima_instance" -- sudo systemctl reset-failed ampule-claude-mock.service
limactl shell "$lima_instance" -- sudo systemctl restart ampule-claude-mock.service

limactl shell "$lima_instance" -- sudo systemctl is-active --quiet ampule-host-only-network.service
limactl shell "$lima_instance" -- sudo systemctl is-active --quiet ampule-claude-mock.service
limactl shell "$lima_instance" -- sh -ec '
	check=1
	while [ "$check" -le 40 ]; do
		if curl -fsS http://172.16.0.1:18082/healthz 2>/dev/null | grep -q '\''"model":"ampule-claude-mock"'\''; then
			exit 0
		fi
		sleep 0.25
		check=$((check + 1))
	done
	echo "Claude mock did not become ready after 10 seconds" >&2
	exit 1
'

echo "Ampule's host-only Claude Code lab is ready in Lima instance $lima_instance"

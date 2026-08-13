#!/bin/sh
set -eu

lima_instance=${LIMA_INSTANCE:-firecracker-lab}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
remote_stage=/tmp/ampule-pi-setup

command -v limactl >/dev/null 2>&1 || {
	echo "missing required command: limactl" >&2
	exit 1
}

limactl shell "$lima_instance" -- mkdir -p "$remote_stage"
for relative_path in \
	deploy/lima/setup-host-only-network.sh \
	deploy/lima/install-mock-llm.sh \
	deploy/lima/ampule-host-only-network.service \
	deploy/lima/ampule-pi-mock.service \
	deploy/lima/pi-models.json \
	deploy/lima/mock-llm.yaml \
	deploy/lima/mock-llm-package-lock.json; do
	limactl copy "$repo_root/$relative_path" "$lima_instance:$remote_stage/$(basename "$relative_path")"
done

limactl shell "$lima_instance" -- sudo install -d -m 0755 /usr/local/libexec/ampule /etc/ampule
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/setup-host-only-network.sh" /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/install-mock-llm.sh" /usr/local/libexec/ampule/install-mock-llm
limactl shell "$lima_instance" -- sudo /usr/local/libexec/ampule/install-mock-llm
limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/pi-models.json" /etc/ampule/pi-models.json
limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/mock-llm.yaml" /etc/ampule/mock-llm.yaml
for unit in ampule-host-only-network.service ampule-pi-mock.service; do
	limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/$unit" "/etc/systemd/system/$unit"
done
limactl shell "$lima_instance" -- sudo systemctl daemon-reload
limactl shell "$lima_instance" -- sudo systemctl enable ampule-host-only-network.service ampule-pi-mock.service
limactl shell "$lima_instance" -- sudo /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo systemctl start ampule-host-only-network.service
limactl shell "$lima_instance" -- sudo systemctl reset-failed ampule-pi-mock.service
limactl shell "$lima_instance" -- sudo systemctl restart ampule-pi-mock.service

limactl shell "$lima_instance" -- sudo systemctl is-active --quiet ampule-host-only-network.service
limactl shell "$lima_instance" -- sudo systemctl is-active --quiet ampule-pi-mock.service
limactl shell "$lima_instance" -- sh -ec '
	check=1
	while [ "$check" -le 40 ]; do
		if curl -fsS http://172.16.0.1:18081/health 2>/dev/null | grep -q '\''"status":"healthy"'\'' &&
			curl -fsS http://172.16.0.1:18081/ready 2>/dev/null | grep -q '\''"status":"ready"'\'' &&
			curl -fsS http://172.16.0.1:18081/v1/models 2>/dev/null | grep -q '\''"id":"ampule-pi-mock"'\''; then
			exit 0
		fi
		sleep 0.25
		check=$((check + 1))
	done
	echo "Pi mock did not become ready after 10 seconds" >&2
	exit 1
'

echo "Ampule's host-only Pi lab is ready in Lima instance $lima_instance"

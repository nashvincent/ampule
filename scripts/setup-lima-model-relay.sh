#!/bin/sh
set -eu

lima_instance=${LIMA_INSTANCE:-firecracker-lab}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
remote_stage=/tmp/ampule-model-relay-setup
relay_binary=$repo_root/bin/model-relay-linux-arm64

command -v limactl >/dev/null 2>&1 || {
	echo "missing required command: limactl" >&2
	exit 1
}
[ -x "$relay_binary" ] || {
	echo "missing relay binary: run make model-relay-build first" >&2
	exit 1
}

limactl shell "$lima_instance" -- mkdir -p "$remote_stage"
limactl copy "$relay_binary" "$lima_instance:$remote_stage/ampule-model-relay"
for relative_path in \
	deploy/lima/setup-host-only-network.sh \
	deploy/lima/install-mock-llm.sh \
	deploy/lima/ampule-host-only-network.service \
	deploy/lima/ampule-pi-mock.service \
	deploy/lima/ampule-claude-mock.service \
	deploy/lima/ampule-model-relay.service \
	deploy/lima/anthropic-mock.py \
	deploy/lima/model-routes.json \
	deploy/lima/pi-models.json \
	deploy/lima/mock-llm.yaml \
	deploy/lima/mock-llm-package-lock.json; do
	limactl copy "$repo_root/$relative_path" "$lima_instance:$remote_stage/$(basename "$relative_path")"
done

limactl shell "$lima_instance" -- sudo sh -ec '
	getent group ampule-relay >/dev/null || groupadd --system ampule-relay
	id ampule-relay >/dev/null 2>&1 || useradd --system --gid ampule-relay --home-dir /nonexistent --shell /usr/sbin/nologin ampule-relay
	install -d -m 0755 /usr/local/libexec/ampule /etc/ampule
	install -d -m 0700 /etc/ampule/credentials
	for credential in pi-upstream-key claude-upstream-key; do
		path=/etc/ampule/credentials/$credential
		if [ ! -s "$path" ]; then
			umask 077
			openssl rand -hex 32 >"$path"
		fi
		chown root:root "$path"
		chmod 0600 "$path"
	done
	ensure_local_credential() {
		path=/etc/ampule/credentials/$1
		expected=$2
		if [ ! -e "$path" ]; then
			umask 077
			printf %s "$expected" >"$path"
		elif [ ! -s "$path" ] || ! test "$(cat "$path")" = "$expected"; then
			echo "existing local development credential $path does not match the Helm deployment" >&2
			exit 1
		fi
	}
	ensure_local_credential checkpoint-access-key ampule-local-checkpoints
	ensure_local_credential checkpoint-secret-key ampule-local-checkpoints-only
	chown root:root /etc/ampule/credentials/checkpoint-access-key /etc/ampule/credentials/checkpoint-secret-key
	chmod 0600 /etc/ampule/credentials/checkpoint-access-key /etc/ampule/credentials/checkpoint-secret-key
'
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/setup-host-only-network.sh" /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/install-mock-llm.sh" /usr/local/libexec/ampule/install-mock-llm
limactl shell "$lima_instance" -- sudo /usr/local/libexec/ampule/install-mock-llm
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/anthropic-mock.py" /usr/local/libexec/ampule/anthropic-mock
limactl shell "$lima_instance" -- sudo install -m 0755 "$remote_stage/ampule-model-relay" /usr/local/bin/ampule-model-relay
limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/model-routes.json" /etc/ampule/model-routes.json
limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/pi-models.json" /etc/ampule/pi-models.json
limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/mock-llm.yaml" /etc/ampule/mock-llm.yaml
for unit in ampule-host-only-network.service ampule-pi-mock.service ampule-claude-mock.service ampule-model-relay.service; do
	limactl shell "$lima_instance" -- sudo install -m 0644 "$remote_stage/$unit" "/etc/systemd/system/$unit"
done

limactl shell "$lima_instance" -- sudo systemctl daemon-reload
limactl shell "$lima_instance" -- sudo systemctl enable \
	ampule-host-only-network.service ampule-pi-mock.service \
	ampule-claude-mock.service ampule-model-relay.service
limactl shell "$lima_instance" -- sudo /usr/local/libexec/ampule/setup-host-only-network
limactl shell "$lima_instance" -- sudo systemctl restart \
	ampule-host-only-network.service ampule-pi-mock.service \
	ampule-claude-mock.service ampule-model-relay.service

limactl shell "$lima_instance" -- sh -ec '
	check=1
	while [ "$check" -le 40 ]; do
		if curl -fsS http://127.0.0.1:19081/health 2>/dev/null | grep -q '\''"status":"healthy"'\'' &&
			curl -fsS http://127.0.0.1:19082/healthz 2>/dev/null | grep -q '\''"model":"ampule-claude-mock"'\'' &&
			sudo curl --fail --silent --show-error --unix-socket /run/ampule/model-relay.sock http://localhost/healthz 2>/dev/null | grep -q '\''"status"'\''; then
			exit 0
		fi
		sleep 0.25
		check=$((check + 1))
	done
	echo "model relay stack did not become ready after 10 seconds" >&2
	exit 1
'

echo "Ampule's attempt-bound model relay is ready in Lima instance $lima_instance"

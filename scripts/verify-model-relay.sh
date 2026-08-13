#!/bin/sh
set -eu

api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
lima_instance=${LIMA_INSTANCE:-firecracker-lab}
repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)

for command in curl limactl; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done

session_from_result() {
	result=$1
	session=$(printf '%s\n' "$result" | sed -n 's/^session: //p' | tail -n 1)
	case "$session" in
		ses_[A-Za-z0-9_]*) printf '%s' "$session" ;;
		*) echo "harness verifier did not report a valid session ID" >&2; return 1 ;;
	esac
}

echo "[1/5] checking the relay's trusted-host boundary"
limactl shell "$lima_instance" -- sudo sh -ec '
	for service in ampule-host-only-network ampule-pi-mock ampule-claude-mock ampule-model-relay ampule-node-agent; do
		systemctl is-active --quiet "$service.service"
	done
	test "$(stat -c %a:%U:%G /etc/ampule/credentials)" = 700:root:root
	for credential in pi-upstream-key claude-upstream-key checkpoint-access-key checkpoint-secret-key; do
		test "$(stat -c %a:%U:%G /etc/ampule/credentials/$credential)" = 600:root:root
		test -s "/etc/ampule/credentials/$credential"
	done
	ss -ltn | grep -q "127.0.0.1:19081"
	ss -ltn | grep -q "127.0.0.1:19082"
	ss -ltn | grep -q "172.16.0.1:18083"
	! ss -ltn | grep -q "172.16.0.1:19081"
	! ss -ltn | grep -q "172.16.0.1:19082"
	test "$(cat /proc/sys/net/ipv6/conf/ampule-tap0/disable_ipv6)" = 1
	! ip -6 address show dev ampule-tap0 scope link | grep -q "inet6 "
	curl -fsS --unix-socket /run/ampule/model-relay.sock http://localhost/healthz |
		grep -q '\''"status":"ok"'\''
	rules=$(iptables -w 5 -S AMPULE_TAP_INPUT)
	test "$(printf "%s\n" "$rules" | grep -c -- "--dport 18083.*--ctstate NEW.*-j ACCEPT")" = 1
	! printf "%s\n" "$rules" | grep -q -- "--dport 18081"
	! printf "%s\n" "$rules" | grep -q -- "--dport 18082"
	printf "%s\n" "$rules" | tail -n 1 | grep -q -- "-j REJECT"
'

echo "[2/5] running the raw-process lifecycle and firewall proof"
raw_result=$("$repo_root/scripts/verify-local-mvp.sh")
printf '%s\n' "$raw_result"
raw_session=$(session_from_result "$raw_result")

echo "[3/5] running Pi through its attempt-bound OpenAI-compatible route"
pi_result=$("$repo_root/scripts/verify-pi-harness.sh")
printf '%s\n' "$pi_result"
pi_session=$(session_from_result "$pi_result")

echo "[4/5] running Claude Code through relay-owned authentication"
claude_result=$("$repo_root/scripts/verify-claude-code-harness.sh")
printf '%s\n' "$claude_result"
claude_session=$(session_from_result "$claude_result")

echo "[5/5] checking credential absence and terminal cleanup"
# Keep this check inside the trusted execution host: credential values never
# cross back into the caller's arguments, environment, output, or temp files.
limactl shell "$lima_instance" -- sudo sh -ec '
	api_url=$1
	shift
	temp_dir=$(mktemp -d)
	trap '\''rm -rf "$temp_dir"'\'' EXIT HUP INT TERM
	journal_file="$temp_dir/journal"
	environment_file="$temp_dir/environment"
	journalctl -u ampule-node-agent.service -u ampule-model-relay.service --no-pager >"$journal_file"
	systemctl show ampule-node-agent.service --property=Environment --value >"$environment_file"
	for session_id in "$@"; do
		stream_file="$temp_dir/$session_id.stream"
		set +e
		curl -fsS --max-time 3 "$api_url/v1/sessions/$session_id/stream?cursor=0" >"$stream_file" 2>/dev/null
		curl_status=$?
		set -e
		case "$curl_status" in 0|28) ;; *) exit "$curl_status" ;; esac
		grep -q "^event:" "$stream_file"
	done
	assert_absent_files() {
		pattern_file=$1
		message=$2
		shift 2
		if grep -aFq -f "$pattern_file" "$@"; then
			echo "$message" >&2
			exit 1
		else
			status=$?
			[ "$status" -eq 1 ] || exit "$status"
		fi
	}
	for credential_name in pi-upstream-key claude-upstream-key checkpoint-access-key checkpoint-secret-key; do
		credential_path="/etc/ampule/credentials/$credential_name"
		test -s "$credential_path"

		if grep -aFrq -f "$credential_path" /var/lib/ampule; then
			echo "an upstream credential entered execution-node session or attempt data" >&2
			exit 1
		else
			scan_status=$?
			if [ "$scan_status" -ne 1 ]; then
				echo "could not scan execution-node data for credential absence" >&2
				exit 1
			fi
		fi
		assert_absent_files "$credential_path" "an upstream credential entered non-secret route or harness configuration" \
			/etc/ampule/model-routes.json /etc/ampule/pi-models.json /etc/systemd/system/ampule-node-agent.service
		for session_id in "$@"; do
			assert_absent_files "$credential_path" "an upstream credential entered persisted native event replay" \
				"$temp_dir/$session_id.stream"
		done
		assert_absent_files "$credential_path" "an upstream credential entered model-relay or node-agent logs" "$journal_file"
		assert_absent_files "$credential_path" "an upstream credential entered the node-agent environment" "$environment_file"
	done
	! pgrep -x firecracker >/dev/null
' sh "http://host.lima.internal:18080" "$raw_session" "$pi_session" "$claude_session"

echo "Ampule model relay verified"
echo "sessions: $raw_session, $pi_session, $claude_session"

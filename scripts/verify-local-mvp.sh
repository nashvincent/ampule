#!/bin/sh
set -eu

api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
lima_instance=${LIMA_INSTANCE:-firecracker-lab}
run_token="verify-$(date +%s)-$$"
marker="ampule-$run_token"

for command in curl jq limactl; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "missing required command: $command" >&2
		exit 1
	}
done

wait_for_request_state() {
	session_id=$1
	request_id=$2
	wanted_state=$3
	max_checks=$4
	check=1
	while [ "$check" -le "$max_checks" ]; do
		last_state=$(curl -fsS "$api_url/v1/sessions/$session_id/requests/$request_id" | jq -r .state)
		if [ "$last_state" = "$wanted_state" ]; then
			return 0
		fi
		case "$last_state" in
		completed|cancelled|failed)
			echo "request $request_id reached $last_state while waiting for $wanted_state" >&2
			return 1
			;;
		esac
		sleep 1
		check=$((check + 1))
	done
	echo "request $request_id did not reach $wanted_state after $max_checks checks" >&2
	return 1
}

create_request() {
	session_id=$1
	idempotency_key=$2
	request_body=$3
	curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
		-H 'Content-Type: application/json' \
		-H "Idempotency-Key: $idempotency_key" \
		--data "$request_body"
}

echo "[1/7] checking the local API"
curl -fsS "$api_url/healthz" | jq -e '.product == "ampule" and .status == "ok"' >/dev/null
curl -fsS "$api_url/readyz" | jq -e '.status == "ready"' >/dev/null
limactl shell "$lima_instance" -- python3 -c \
	'import socket; socket.create_connection(("172.16.0.1", 22), 2).close()'

echo "[2/7] creating a raw-process AgentSession"
session_json=$(curl -fsS -X POST "$api_url/v1/sessions" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-session" \
	--data '{"harness":"raw-process"}')
session_id=$(printf '%s' "$session_json" | jq -er .id)

echo "[3/7] writing the workspace in microVM attempt one"
firewall_probe='import socket,sys; allowed=socket.create_connection(("172.16.0.1",18083),2); allowed.close(); print("ampule-firewall-allowed:18083"); blocked=[]
for port in (22,18081,18082):
 connection=socket.socket(); connection.settimeout(2); result=connection.connect_ex(("172.16.0.1",port)); connection.close(); print(f"ampule-firewall-blocked:{port}:{result}"); blocked.append(result != 0)
ipv6_disabled=open("/proc/sys/net/ipv6/conf/eth0/disable_ipv6").read().strip()=="1"; connection=socket.socket(socket.AF_INET6); connection.settimeout(2); ipv6_result=connection.connect_ex(("fe80::1",22,0,socket.if_nametoindex("eth0"))); connection.close(); print(f"ampule-ipv6-disabled:{ipv6_disabled}:{ipv6_result}")
sys.exit(0 if all(blocked) and ipv6_disabled and ipv6_result != 0 else 1)'
first_body=$(jq -nc --arg marker "$marker" --arg probe "$firewall_probe" \
	'{input:{argv:["/bin/sh","-lc",("/usr/bin/python3 -c " + ($probe|@sh) + " && printf %s " + ($marker|@sh) + " > /workspace/persisted.txt; cat /workspace/persisted.txt")],cwd:"/workspace"}}')
first_json=$(create_request "$session_id" "$run_token-request-1" "$first_body")
first_request=$(printf '%s' "$first_json" | jq -er .id)
wait_for_request_state "$session_id" "$first_request" completed 90
first_attempt=$(curl -fsS "$api_url/v1/sessions/$session_id/requests/$first_request" | jq -er .attempt_id)

echo "[4/7] restoring that workspace in microVM attempt two"
second_body='{"input":{"argv":["/bin/sh","-lc","cat /workspace/persisted.txt"],"cwd":"/workspace"}}'
second_json=$(create_request "$session_id" "$run_token-request-2" "$second_body")
second_request=$(printf '%s' "$second_json" | jq -er .id)
wait_for_request_state "$session_id" "$second_request" completed 90
second_attempt=$(curl -fsS "$api_url/v1/sessions/$session_id/requests/$second_request" | jq -er .attempt_id)
[ "$first_attempt" != "$second_attempt" ] || {
	echo "both requests unexpectedly used the same execution attempt" >&2
	exit 1
}

echo "[5/7] sending stdin to a live guest process"
input_body='{"input":{"argv":["/bin/sh","-lc","read line; printf \"got:%s\" \"$line\""],"cwd":"/workspace"}}'
input_json=$(create_request "$session_id" "$run_token-input-request" "$input_body")
input_request=$(printf '%s' "$input_json" | jq -er .id)
wait_for_request_state "$session_id" "$input_request" running 90
curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests/$input_request/input" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-input" \
	--data '{"data_utf8":"hello-from-input\n"}' >/dev/null
curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests/$input_request/input" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-input" \
	--data '{"data_utf8":"hello-from-input\n"}' >/dev/null
wait_for_request_state "$session_id" "$input_request" completed 60

echo "[6/7] cancelling a live guest process"
cancel_body='{"input":{"argv":["/bin/sh","-lc","sleep 120"],"cwd":"/workspace"}}'
cancel_json=$(create_request "$session_id" "$run_token-cancel-request" "$cancel_body")
cancel_request=$(printf '%s' "$cancel_json" | jq -er .id)
wait_for_request_state "$session_id" "$cancel_request" running 90
curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests/$cancel_request/cancel" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-cancel" \
	--data '{}' >/dev/null
wait_for_request_state "$session_id" "$cancel_request" cancelled 60
curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests/$cancel_request/cancel" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-cancel" \
	--data '{}' >/dev/null

echo "[7/7] checking replay, pause/resume, and teardown"
stream=$(curl -sS --max-time 3 "$api_url/v1/sessions/$session_id/stream?cursor=0" 2>/dev/null || true)
printf '%s' "$stream" | grep -F "$marker" >/dev/null
printf '%s' "$stream" | grep -F 'ampule-firewall-allowed:18083' >/dev/null
for port in 22 18081 18082; do
	printf '%s' "$stream" | grep -F "ampule-firewall-blocked:$port:" >/dev/null
done
printf '%s' "$stream" | grep -F 'ampule-ipv6-disabled:True:' >/dev/null
printf '%s' "$stream" | grep -F 'got:hello-from-input' >/dev/null
if printf '%s' "$stream" | grep -F 'run.changed_files' >/dev/null; then
	echo "guest unexpectedly emitted removed changed-file tracking" >&2
	exit 1
fi

for action in pause pause resume resume; do
	curl -fsS -X POST "$api_url/v1/sessions/$session_id/$action" \
		-H "Idempotency-Key: $run_token-$action" \
		--data '{}' >/dev/null
done
curl -fsS "$api_url/v1/sessions/$session_id" | jq -e '.state == "active" and (.active_attempt_id // "") == ""' >/dev/null

check=1
while [ "$check" -le 10 ]; do
	if ! limactl shell "$lima_instance" -- pgrep -x firecracker >/dev/null 2>&1; then
		break
	fi
	sleep 1
	check=$((check + 1))
done
if limactl shell "$lima_instance" -- pgrep -x firecracker >/dev/null 2>&1; then
	echo "a Firecracker process remained after the terminal request" >&2
	exit 1
fi

echo "Ampule local MVP verified"
echo "session: $session_id"
echo "attempts: $first_attempt, $second_attempt"

#!/bin/sh
set -eu

api_url=${AMPULE_API_URL:-http://127.0.0.1:18080}
lima_instance=${LIMA_INSTANCE:-firecracker-lab}
run_token="pi-verify-$(date +%s)-$$"
continuity_token="AMPULE_PI_${run_token}"
model=ampule-pi-mock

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

create_pi_request() {
	session_id=$1
	idempotency_key=$2
	message=$3
	body=$(jq -nc \
		--arg message "$message" \
		--arg model "$model" \
		'{input:{message:$message,model:$model,thinking:"off"}}')
	curl -fsS -X POST "$api_url/v1/sessions/$session_id/requests" \
		-H 'Content-Type: application/json' \
		-H "Idempotency-Key: $idempotency_key" \
		--data "$body"
}

verify_guest_host_firewall() {
	limactl shell "$lima_instance" -- python3 -c \
		'import socket; socket.create_connection(("172.16.0.1", 22), 2).close()'
	probe_session_json=$(curl -fsS -X POST "$api_url/v1/sessions" \
		-H 'Content-Type: application/json' \
		-H "Idempotency-Key: $run_token-firewall-session" \
		--data '{"harness":"raw-process"}')
	probe_session=$(printf '%s' "$probe_session_json" | jq -er .id)
probe_code='import socket,sys; allowed=socket.create_connection(("172.16.0.1",18083),2); allowed.close(); print("ampule-firewall-allowed:18083"); blocked=[]
for port in (22,18081,18082):
 connection=socket.socket(); connection.settimeout(2); result=connection.connect_ex(("172.16.0.1",port)); connection.close(); print(f"ampule-firewall-blocked:{port}:{result}"); blocked.append(result != 0)
ipv6_disabled=open("/proc/sys/net/ipv6/conf/eth0/disable_ipv6").read().strip()=="1"; connection=socket.socket(socket.AF_INET6); connection.settimeout(2); ipv6_result=connection.connect_ex(("fe80::1",22,0,socket.if_nametoindex("eth0"))); connection.close(); print(f"ampule-ipv6-disabled:{ipv6_disabled}:{ipv6_result}")
sys.exit(0 if all(blocked) and ipv6_disabled and ipv6_result != 0 else 1)'
	probe_body=$(jq -nc --arg code "$probe_code" \
		'{input:{argv:["/usr/bin/python3","-c",$code],cwd:"/workspace"}}')
	probe_json=$(curl -fsS -X POST "$api_url/v1/sessions/$probe_session/requests" \
		-H 'Content-Type: application/json' \
		-H "Idempotency-Key: $run_token-firewall-request" \
		--data "$probe_body")
	probe_request=$(printf '%s' "$probe_json" | jq -er .id)
	wait_for_request_state "$probe_session" "$probe_request" completed 120
	probe_stream=$(curl -sS --max-time 3 "$api_url/v1/sessions/$probe_session/stream?cursor=0" 2>/dev/null || true)
	printf '%s' "$probe_stream" | grep -F 'ampule-firewall-allowed:18083' >/dev/null || {
		echo "guest could not reach the allowed model relay" >&2
		exit 1
	}
	for port in 22 18081 18082; do
		printf '%s' "$probe_stream" | grep -F "ampule-firewall-blocked:$port:" >/dev/null || {
			echo "guest did not prove that host port $port was blocked" >&2
			exit 1
		}
	done
	printf '%s' "$probe_stream" | grep -F 'ampule-ipv6-disabled:True:' >/dev/null || {
		echo "guest IPv6 was not disabled" >&2
		exit 1
	}
}

reset_mock_scenario() {
	limactl shell "$lima_instance" -- sh -ec '
		curl -fsS -X DELETE http://127.0.0.1:19081/config >/dev/null
		curl -fsS -X POST http://127.0.0.1:19081/config \
			-H "Content-Type: application/x-yaml" \
			--data-binary @/etc/ampule/mock-llm.yaml >/dev/null
	'
}

echo "[1/5] checking the isolated Lima model endpoint and guest-to-host firewall"
reset_mock_scenario
limactl shell "$lima_instance" -- sh -ec \
	'test "$(cat /proc/sys/net/ipv4/ip_forward)" = 0; test "$(cat /proc/sys/net/ipv6/conf/ampule-tap0/disable_ipv6)" = 1; ! ip -6 addr show dev ampule-tap0 scope link | grep -q "inet6 "; ip -4 addr show dev ampule-tap0 | grep -q "172.16.0.1/30"; ! ip -4 route show dev ampule-tap0 | grep -q "^default "; curl -fsS http://127.0.0.1:19081/health; curl -fsS http://127.0.0.1:19081/ready; curl -fsS http://127.0.0.1:19081/v1/models; sudo curl -fsS --unix-socket /run/ampule/model-relay.sock http://localhost/healthz' \
	| jq -se '.[0].status == "healthy" and .[1].status == "ready" and .[2].data[0].id == "ampule-pi-mock" and .[3].status == "ok"' >/dev/null
verify_guest_host_firewall

negative_token="AMPULE_PI_NEGATIVE_${run_token}"
first_probe=$(jq -nc --arg token "$negative_token" --arg model "$model" \
	'{model:$model,stream:false,messages:[{role:"user",content:[{type:"text",text:$token}]}]}')
first_probe_body=$(limactl shell "$lima_instance" -- curl -fsS \
	-X POST http://127.0.0.1:19081/v1/chat/completions \
	-H 'Content-Type: application/json' --data "$first_probe")
printf '%s' "$first_probe_body" | jq -e --arg ack "PI_FIRST_ACK:$negative_token" \
	'.choices[0].message.content == $ack' >/dev/null
broken_resume=$(jq -nc --arg token "$negative_token" --arg model "$model" \
	'{model:$model,stream:false,messages:[{role:"user",content:[{type:"text",text:$token}]},{role:"user",content:[{type:"text",text:"AMPULE_PI_RESUME"}]}]}')
broken_result=$(limactl shell "$lima_instance" -- curl -sS -w '\n%{http_code}' \
	-X POST http://127.0.0.1:19081/v1/chat/completions \
	-H 'Content-Type: application/json' --data "$broken_resume")
broken_status=$(printf '%s\n' "$broken_result" | tail -n 1)
broken_body=$(printf '%s\n' "$broken_result" | sed '$d')
[ "$broken_status" = 409 ] || {
	echo "mock provider returned $broken_status for broken resume history; expected 409" >&2
	exit 1
}
printf '%s' "$broken_body" | jq -e '.error.type == "ampule_mock_scenario_mismatch"' >/dev/null || {
	echo "mock provider accepted a resume request without prior assistant history" >&2
	exit 1
}
printf '%s' "$broken_body" | grep -F 'PI_RESUME_ACK:' >/dev/null && {
	echo "mock provider emitted a resume acknowledgement for broken history" >&2
	exit 1
}
reset_mock_scenario

echo "[2/5] creating a durable Pi AgentSession"
session_json=$(curl -fsS -X POST "$api_url/v1/sessions" \
	-H 'Content-Type: application/json' \
	-H "Idempotency-Key: $run_token-session" \
	--data '{"harness":"pi"}')
session_id=$(printf '%s' "$session_json" | jq -er .id)

echo "[3/5] running the first Pi request in a fresh microVM"
first_message=$continuity_token
first_json=$(create_pi_request "$session_id" "$run_token-request-1" "$first_message")
first_request=$(printf '%s' "$first_json" | jq -er .id)
wait_for_request_state "$session_id" "$first_request" completed 120
first_attempt=$(curl -fsS "$api_url/v1/sessions/$session_id/requests/$first_request" | jq -er .attempt_id)

echo "[4/5] continuing that native Pi session in a replacement microVM"
second_message=AMPULE_PI_RESUME
second_json=$(create_pi_request "$session_id" "$run_token-request-2" "$second_message")
second_request=$(printf '%s' "$second_json" | jq -er .id)
wait_for_request_state "$session_id" "$second_request" completed 120
second_attempt=$(curl -fsS "$api_url/v1/sessions/$session_id/requests/$second_request" | jq -er .attempt_id)
[ "$first_attempt" != "$second_attempt" ] || {
	echo "both Pi requests unexpectedly used the same execution attempt" >&2
	exit 1
}

echo "[5/5] proving native JSON replay and conversation continuity"
stream=$(curl -sS --max-time 3 "$api_url/v1/sessions/$session_id/stream?cursor=0" 2>/dev/null || true)
harness_events=$(printf '%s\n' "$stream" | grep -c '^event: harness$' || true)
[ "$harness_events" -ge 2 ] || {
	echo "expected at least two native Pi harness records, got $harness_events" >&2
	exit 1
}
printf '%s' "$stream" | grep -F "PI_FIRST_ACK:$continuity_token" >/dev/null || {
	echo "first Pi acknowledgement was not retained in the native stream" >&2
	exit 1
}
printf '%s' "$stream" | grep -F "PI_RESUME_ACK:$continuity_token:users=2" >/dev/null || {
	echo "replacement Pi process did not receive the prior native conversation" >&2
	exit 1
}

if limactl shell "$lima_instance" -- pgrep -x firecracker >/dev/null 2>&1; then
	echo "a Firecracker process remained after the terminal Pi request" >&2
	exit 1
fi

echo "Ampule Pi harness verified"
echo "session: $session_id"
echo "attempts: $first_attempt, $second_attempt"
echo "continuity: $continuity_token"

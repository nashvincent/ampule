#!/bin/sh
set -eu

tap_name=${AMPULE_NETWORK_TAP:-ampule-tap0}
tap_owner=${AMPULE_TAP_OWNER:-nashvincent}
host_cidr=${AMPULE_TAP_HOST_CIDR:-172.16.0.1/30}

command -v ip >/dev/null 2>&1 || {
	echo "iproute2 is required" >&2
	exit 1
}
id "$tap_owner" >/dev/null 2>&1 || {
	echo "TAP owner does not exist: $tap_owner" >&2
	exit 1
}

# This lab network deliberately has no router. The guest can reach only services
# bound to the host side of this point-to-point subnet.
sysctl -q -w net.ipv4.ip_forward=0 >/dev/null
if [ -e /proc/sys/net/ipv6/conf/all/forwarding ]; then
	sysctl -q -w net.ipv6.conf.all.forwarding=0 >/dev/null
fi

if ! ip link show dev "$tap_name" >/dev/null 2>&1; then
	ip tuntap add dev "$tap_name" mode tap user "$tap_owner"
fi
ip addr replace "$host_cidr" dev "$tap_name"
ip link set dev "$tap_name" up

# Do not create a default route, forwarding rule, bridge, or NAT rule here.
ip -4 route show dev "$tap_name" | grep -q '^172\.16\.0\.0/30 '
test "$(cat /proc/sys/net/ipv4/ip_forward)" = 0


#!/bin/sh
set -eu

tap_name=${AMPULE_NETWORK_TAP:-ampule-tap0}
tap_owner=${AMPULE_TAP_OWNER:-nashvincent}
host_cidr=${AMPULE_TAP_HOST_CIDR:-172.16.0.1/30}
guest_cidr=${AMPULE_TAP_GUEST_CIDR:-172.16.0.2/32}
firewall_chain=AMPULE_TAP_INPUT

for command in ip iptables; do
	command -v "$command" >/dev/null 2>&1 || {
		echo "$command is required" >&2
		exit 1
	}
done
id "$tap_owner" >/dev/null 2>&1 || {
	echo "TAP owner does not exist: $tap_owner" >&2
	exit 1
}
host_address=${host_cidr%/*}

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
# Disable IPv6 on this interface before bringing it up. Merely disabling IPv6
# forwarding does not stop a guest from reaching host services over link-local
# addresses and bypassing the IPv4 INPUT chain below.
if [ -e "/proc/sys/net/ipv6/conf/$tap_name/disable_ipv6" ]; then
	sysctl -q -w "net.ipv6.conf.$tap_name.disable_ipv6=1" >/dev/null
	ip -6 address flush dev "$tap_name" scope link || true
fi
ip link set dev "$tap_name" up

# The TAP is intentionally more restrictive than an ordinary host-only
# network. A guest may reach only the attempt-bound model relay;
# host SSH and every other service remain outside the sandbox boundary. Keep
# all policy in an Ampule-owned chain and attach it before unrelated INPUT
# rules so an existing broad host allow rule cannot bypass this boundary.
if iptables -w 5 -n -L "$firewall_chain" >/dev/null 2>&1; then
	iptables -w 5 -F "$firewall_chain"
else
	iptables -w 5 -N "$firewall_chain"
fi
iptables -w 5 -A "$firewall_chain" \
	-s "$guest_cidr" -d "$host_address" \
	-m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
iptables -w 5 -A "$firewall_chain" \
	-s "$guest_cidr" -d "$host_address" -p tcp --dport 18083 \
	-m conntrack --ctstate NEW -j ACCEPT
iptables -w 5 -A "$firewall_chain" -j REJECT --reject-with icmp-port-unreachable

if iptables -w 5 -C INPUT -i "$tap_name" -j "$firewall_chain" >/dev/null 2>&1; then
	iptables -w 5 -D INPUT -i "$tap_name" -j "$firewall_chain"
fi
iptables -w 5 -I INPUT 1 -i "$tap_name" -j "$firewall_chain"

# Do not create a default route, forwarding rule, bridge, or NAT rule here.
ip -4 route show dev "$tap_name" | grep -q '^172\.16\.0\.0/30 '
test "$(cat /proc/sys/net/ipv4/ip_forward)" = 0
if [ -e "/proc/sys/net/ipv6/conf/$tap_name/disable_ipv6" ]; then
	test "$(cat "/proc/sys/net/ipv6/conf/$tap_name/disable_ipv6")" = 1
	! ip -6 address show dev "$tap_name" scope link | grep -q 'inet6 '
fi
iptables -w 5 -C INPUT -i "$tap_name" -j "$firewall_chain"
iptables -w 5 -C "$firewall_chain" \
	-s "$guest_cidr" -d "$host_address" -p tcp --dport 18083 \
	-m conntrack --ctstate NEW -j ACCEPT

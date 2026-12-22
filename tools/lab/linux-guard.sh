#!/usr/bin/env bash
# Disposable GitHub-hosted Linux runner only. Never change host routes.
set -euo pipefail
[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted ]]
[[ -c /dev/net/tun && ! -e /usr/lib/bypass-manager ]]
if ! test -x /usr/sbin/nft; then
  sudo -n apt-get update -qq
  sudo -n apt-get install -y nftables
fi
echo "82b7f19e7e5b381d317d4396c1e5d7849ac123ba2719ca4feb9cf1a627befc0f  $BM_COMPONENTS/sing-box" | sha256sum -c
go build -trimpath -o "$RUNNER_TEMP/bypass-net" ./cmd/bypass-net
for cmd in bypass-manager bypass-ctl; do
  go build -trimpath -o "$RUNNER_TEMP/$cmd" "./cmd/$cmd"
  sudo -n install -D -m 0755 "$RUNNER_TEMP/$cmd" "/usr/lib/bypass-manager/$cmd"
done
guard_ns="bypass-ci-$GITHUB_RUN_ID"
full_client="bypass-full-c-$GITHUB_RUN_ID"
full_ext="bypass-full-x-$GITHUB_RUN_ID"
cleanup() {
  sudo -n ip netns del "$guard_ns" 2>/dev/null || true
  sudo -n ip netns del "$full_client" 2>/dev/null || true
  sudo -n ip netns del "$full_ext" 2>/dev/null || true
  sudo -n ip link del veth-c 2>/dev/null || true
  sudo -n ip link del veth-x 2>/dev/null || true
}
trap cleanup EXIT
sudo -n ip netns add "$guard_ns"
sudo -n install -D -m 0755 "$BM_COMPONENTS/sing-box" /usr/lib/bypass-manager/sing-box
sudo -n ip netns exec "$guard_ns" python3 -I tools/lab/linux_guard_test.py "$guard_ns" "$RUNNER_TEMP/bypass-net"
sudo -n ip netns del "$guard_ns" || true

# Use a fresh namespace so the guard test cannot mask a routing loop.
go test -c -tags components -o "$RUNNER_TEMP/bypass-manager.test" ./cmd/bypass-manager
sudo -n unshare --net -- bash -eu -c '
  ip link set lo up
  ip link add testwan type dummy
  ip addr add 192.0.2.2/24 dev testwan
  ip link set testwan up
  ip route add default via 192.0.2.1 dev testwan
  # §3: IPv6-сторона split-стенда (SplitBridgeConfig несёт fdfe:dcba:9876::1).
  ip -6 addr add 2001:db8::2/64 dev testwan nodad
  ip -6 route add default via 2001:db8::1 dev testwan
  BM_SPLIT_NS=1 "$1" -test.v -test.run "^Test(Split|Uplink)Isolated$" -test.timeout 60s
  if ip rule list | grep -q "lookup 2022"; then exit 1; fi
  if ip -6 rule list | grep -q "lookup 2022"; then exit 1; fi
  if ip -6 route show table all | grep -q "bypass-tun"; then exit 1; fi
' bash "$RUNNER_TEMP/bypass-manager.test"

# Two disposable namespaces joined by veth for the real full-tunnel test.
sudo -n ip netns add "$full_client"
sudo -n ip netns add "$full_ext"
sudo -n ip link add veth-c type veth peer name veth-x
sudo -n ip link set veth-c netns "$full_client"
sudo -n ip link set veth-x netns "$full_ext"
# Disable DAD before bringing the links up: tentative/optimistic flags in
# `ip -j addr` would otherwise differ between the baseline and later snapshots.
sudo -n ip netns exec "$full_client" sysctl -w net.ipv6.conf.veth-c.accept_dad=0 >/dev/null
sudo -n ip netns exec "$full_ext" sysctl -w net.ipv6.conf.veth-x.accept_dad=0 >/dev/null
sudo -n ip -n "$full_client" link set lo up
sudo -n ip -n "$full_client" addr add 10.200.0.2/24 dev veth-c
sudo -n ip -n "$full_client" link set veth-c up
sudo -n ip -n "$full_client" route add default via 10.200.0.1 dev veth-c
sudo -n ip -n "$full_ext" link set lo up
sudo -n ip -n "$full_ext" addr add 10.200.0.1/24 dev veth-x
sudo -n ip -n "$full_ext" link set veth-x up
sudo -n ip -n "$full_ext" addr add 10.200.0.99/32 dev veth-x
sudo -n ip -n "$full_ext" addr add 10.200.0.100/32 dev veth-x
sudo -n ip netns exec "$full_client" env \
  BM_LIVE_FULL_NS=1 \
  BM_LIVE_FULL_CLIENT_NS="$full_client" \
  BM_LIVE_FULL_EXT_NS="$full_ext" \
  BM_LIVE_FULL_CLIENT_IP=10.200.0.2 \
  BM_LIVE_FULL_EXTERNAL_IP=10.200.0.1 \
  BM_LIVE_FULL_IFACE=veth-c \
  BM_LIVE_FULL_ALT1=10.200.0.99 \
  BM_LIVE_FULL_ALT2=10.200.0.100 \
  BM_LIVE_FULL_V6_ADDR=2001:db8::2 \
  BM_LIVE_COMPONENTS_DIR=/usr/lib/bypass-manager \
  "$RUNNER_TEMP/bypass-manager.test" -test.v -test.run '^TestFullTunnelIsolated$' -test.timeout 360s

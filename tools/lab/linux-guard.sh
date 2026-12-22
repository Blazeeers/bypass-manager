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
ns="bypass-ci-$GITHUB_RUN_ID"
sudo -n ip netns add "$ns"
trap 'sudo -n ip netns del "$ns"' EXIT
sudo -n install -D -m 0755 "$BM_COMPONENTS/sing-box" /usr/lib/bypass-manager/sing-box
sudo -n ip netns exec "$ns" python3 -I tools/lab/linux_guard_test.py "$ns" "$RUNNER_TEMP/bypass-net"

# Use a fresh namespace so the guard test cannot mask a routing loop.
go test -c -tags components -o "$RUNNER_TEMP/split.test" ./cmd/bypass-manager
sudo -n unshare --net -- bash -eu -c '
  ip link set lo up
  ip link add testwan type dummy
  ip addr add 192.0.2.2/24 dev testwan
  ip link set testwan up
  ip route add default via 192.0.2.1 dev testwan
  BM_SPLIT_NS=1 "$1" -test.v -test.run "^TestSplitIsolated$" -test.timeout 35s
  if ip rule list | grep -q "lookup 2022"; then exit 1; fi
' bash "$RUNNER_TEMP/split.test"

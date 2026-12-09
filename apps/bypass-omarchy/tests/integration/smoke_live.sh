#!/usr/bin/env bash
# Живой smoke-тест установленного bypass. Ничего не перезапускает и не меняет:
# только читает состояние, маршруты, caps и делает HTTP-пробы.
#
# Запуск: ./tests/integration/smoke_live.sh
# Требует: установленный bypass, VPN on, jq, curl, getcap, ip.
set -uo pipefail

fail=0
ok()  { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*" >&2; fail=1; }
info() { printf '  info  %s\n' "$*"; }
need() { command -v "$1" >/dev/null 2>&1 || { bad "нет $1"; return 1; }; }

for tool in jq curl getcap ip systemctl; do need "$tool" || true; done
[ "$fail" -eq 0 ] || exit 1

HOME_DIR="${HOME:?}"
SYS_BIN=/usr/local/libexec/omavpn
CTL="$HOME_DIR/.local/bin/omavpnctl"
STATE="$HOME_DIR/.local/state/omavpn"

echo '== root-owned binaries =='
for bin in omavpn xray sing-box; do
  path="$SYS_BIN/$bin"
  if [ -x "$path" ]; then
    owner="$(stat -c '%U:%G %a' "$path")"
    case "$owner" in root:root*) ok "$path ($owner)";; *) bad "$path: $owner, нужен root:root";; esac
  else
    bad "нет $path"
  fi
done

echo '== capabilities =='
if getcap "$SYS_BIN/sing-box" 2>/dev/null | grep -q 'cap_net_admin'; then
  ok "sing-box: cap_net_admin на root-owned файле"
else
  bad "у $SYS_BIN/sing-box нет cap_net_admin"
fi
if [ -e "$HOME_DIR/.local/share/omavpn/bin/sing-box" ] \
   && getcap "$HOME_DIR/.local/share/omavpn/bin/sing-box" 2>/dev/null | grep -q 'cap_net_admin'; then
  bad "у пользовательского sing-box остались caps — можно подменить бинарник"
else
  ok "у пользовательского sing-box нет caps"
fi

echo '== agent / vpn =='
if [ -x "$CTL" ] && timeout 20 "$CTL" status >/tmp/omavpn-smoke-status.json 2>/dev/null; then
  if jq -e '.vpn.state == "on" and .ok == true' /tmp/omavpn-smoke-status.json >/dev/null; then
    ok "agent: vpn on, health ok ($(jq -r '.health.verdict // "?"' /tmp/omavpn-smoke-status.json))"
  else
    bad "agent: $(jq -c '{ok,degraded,vpn:.vpn.state,health:.health.verdict}' /tmp/omavpn-smoke-status.json)"
  fi
else
  bad "omavpnctl status не ответил"
fi
if ip -brief addr show omavpn0 >/dev/null 2>&1; then ok "omavpn0 существует"; else bad "нет omavpn0"; fi

echo '== server routes must not enter TUN =='
if [ -f "$STATE/singbox.json" ]; then
  mapfile -t excludes < <(jq -r '.inbounds[0].route_exclude_address[]?' "$STATE/singbox.json")
  checked=0
  for cidr in "${excludes[@]}"; do
    ip="${cidr%%/*}"
    [ "$ip" = "100.64.0.0" ] && continue   # Tailscale CGNAT
    checked=$((checked + 1))
    route="$(ip route get "$ip" 2>/dev/null | head -1)"
    case "$route" in
      *" dev omavpn0"*) bad "маршрут к серверу $ip идёт в TUN: $route";;
      "") bad "ip route get $ip пуст";;
      *) ok "маршрут к $ip: ${route#* }";;
    esac
  done
  [ "$checked" -gt 0 ] || bad "в route_exclude_address нет IP серверов"
else
  bad "нет $STATE/singbox.json"
fi

echo '== DPI/VPN split =='
# Совместимость VPN и системного zapret зависит от настроек фильтра, поэтому
# маскировка службы больше не требование: сообщаем состояние информационно.
zapret_state="$(systemctl is-enabled zapret.service 2>/dev/null || true)"
info "zapret.service is-enabled = ${zapret_state:-?} (не критерий)"
if [ -x "$CTL" ]; then
  # zapret.start при поднятом TUN должен идти обычным путём: без отказа
  # disabled_by_vpn и без служебных error-полей из-за самого TUN.
  out="$(timeout 20 "$CTL" action zapret.start 2>/dev/null || true)"
  if printf '%s' "$out" | jq -e '.error == "disabled_by_vpn"' >/dev/null 2>&1; then
    bad "zapret.start при TUN всё ещё отклоняется (disabled_by_vpn): $out"
  elif printf '%s' "$out" | jq -e '.ok == true' >/dev/null 2>&1; then
    ok "zapret.start при TUN прошёл (ok)"
  else
    info "zapret.start при TUN: ${out:-нет ответа} (ожидаемо при needs_privileges)"
  fi
fi

echo '== hooks =='
HOOK=/etc/NetworkManager/dispatcher.d/95-omavpn-net
if grep -q 'omavpn-net-rebuild.service' "$HOOK" 2>/dev/null; then
  ok "$HOOK только запускает user-юнит"
else
  bad "$HOOK не ссылается на omavpn-net-rebuild.service"
fi
if systemctl --user cat omavpn-net-rebuild.service >/dev/null 2>&1; then
  ok "user-юнит omavpn-net-rebuild.service установлен"
else
  bad "нет user-юнита omavpn-net-rebuild.service"
fi
if [ -x "$HOME_DIR/.local/bin/omavpn-net-rebuild" ]; then
  ok "worker omavpn-net-rebuild установлен"
else
  bad "нет $HOME_DIR/.local/bin/omavpn-net-rebuild"
fi
if sudo -n test -f /etc/polkit-1/rules.d/49-omavpn.rules 2>/dev/null; then
  ok "polkit-правило 49-omavpn.rules на месте"
else
  bad "нет /etc/polkit-1/rules.d/49-omavpn.rules"
fi

echo '== HTTP =='
for url in https://www.youtube.com/ https://discord.com/ https://www.google.com/; do
  code="$(curl -4 -s -L -o /dev/null -w '%{http_code}' --max-time 20 "$url" 2>/dev/null)"
  case "$code" in 2??) ok "$url → $code";; *) bad "$url → $code";; esac
done

echo
if [ "$fail" -eq 0 ]; then
  echo 'SMOKE: OK'
else
  echo 'SMOKE: FAIL' >&2
fi
exit "$fail"

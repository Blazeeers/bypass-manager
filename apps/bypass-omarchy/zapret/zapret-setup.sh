#!/usr/bin/env bash
# Настройка управляемого zapret2. Первый запуск: передать --adopt-zapret2.
# Запуск от root:
#     sudo bash ~/.local/share/omavpn/zapret-setup.sh
#
# Что делает:
#   1. определяет WAN-интерфейс (или берёт WAN_IFACE), задаёт IFACE_WAN,
#      включает nfqws, MODE_FILTER=hostlist и список доменов YouTube/Discord;
#   2. пишет IP серверов omavpn в nozapret-исключение (чтобы не ломать туннель);
#   3. перезапускает zapret2.service.
set -euo pipefail
_HERE="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=/dev/null
. "$_HERE/zapret-env.sh"
. "$_HERE/zapret2-wan.sh"

# -h/--help — до проверки root и до любых изменений конфига.
case "${1:-}" in
  -h|--help)
    sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
    exit 0 ;;
esac

if [ "$(id -u)" -ne 0 ]; then
  echo "Запусти через sudo: sudo bash $0"
  exit 1
fi

case "${1:-}" in
  ""|--adopt-zapret2) [ "$#" -le 1 ] || exit 2 ;;
  *) echo "Использование: $0 [--adopt-zapret2]" >&2; exit 2 ;;
esac
USER_NAME="${SUDO_USER:-${USER:-root}}"
USER_HOME="$(getent passwd "$USER_NAME" | cut -d: -f6)"
CFG="$ZAPRET_CONFIG"
EXCL="$ZAPRET_EXCLUDE"

[ "$ZAPRET_VERSION" = 2 ] && [ -f "$CFG" ] && [ ! -L "$CFG" ] &&
  [ ! -L "$EXCL" ] || { echo "Нужен обычный конфиг zapret2 и исключения без symlink" >&2; exit 1; }
if ! zapret2_managed "$CFG" && ! zapret2_adopted "$CFG" \
   && [ "${1:-}" != --adopt-zapret2 ]; then
  echo "Сторонний zapret2 не изменён. Для явной передачи управления: $0 --adopt-zapret2" >&2
  exit 1
fi

# Ручное принятие (--adopt-zapret2) должно снимать старый phase=failed от
# неудачной авто-попытки, иначе панель врёт про состояние. Best-effort: сбой
# записи не валит настройку. Состояние живёт в /etc/omavpn (ZAPRET2_STATE_DIR),
# а не в $HOME: setup запускается от root, и HOME там /root.
write_adopted_state() {
  local pkg="" ver="" state_sh="$_HERE/zapret2-state.sh"
  [ -f "$state_sh" ] || return 0
  # shellcheck source=/dev/null
  . "$state_sh" 2>/dev/null || return 0
  if command -v z2_zapret2_package >/dev/null 2>&1; then
    pkg="$(z2_zapret2_package 2>/dev/null || true)"
  fi
  if [ -n "$pkg" ] && command -v z2_pkg_version >/dev/null 2>&1; then
    ver="$(z2_pkg_version "$pkg" 2>/dev/null || true)"
  fi
  command -v z2_state_write >/dev/null 2>&1 || return 0
  z2_state_write adopted "setup-adopt" "$pkg" "$ver" "" "" >/dev/null 2>&1 || true
  return 0
}
strategy_lock="${ZAPRET2_STRATEGY_LOCK:-/run/zapret2-strategy.lock}"
if [ "${ZAPRET2_MIGRATION:-0}" = 1 ]; then
  # Мигратор передал уже запертый fd: не освобождаем его до его финальной
  # проверки и не пишем промежуточный adopted поверх состояния миграции.
  [ /proc/self/fd/9 -ef "$strategy_lock" ] || exit 1
else
  exec 9>"$strategy_lock"
fi
flock -n 9 || { echo "Уже выполняется настройка zapret2" >&2; exit 1; }
zapret2_wan || { echo "Нет физического WAN с маршрутом по умолчанию" >&2; exit 1; }

echo "==> Формирую исключение серверов omavpn"
# Считаем во временный файл, а не в $EXCL: раньше `> "$EXCL"` уже обнулял
# боевой список, и при пустом результате (нет sub.json, DNS не разрешил имена
# серверов) скрипт печатал «0 адресов исключено», выходил с кодом 0 и
# перезапускал zapret. Дальше zapret десинкал рукопожатие собственного туннеля —
# то есть «успех» ломал VPN. Теперь пустой результат — ошибка: боевой файл не
# трогаем, zapret не перезапускаем.
EXCL_NEW="$(mktemp)"
backup=
was_active=0
committed=0
cleanup() {
  local rc=$? restored=1
  if [ -n "$backup" ] && [ "$committed" = 0 ]; then
    echo "Откат zapret2: $backup" >&2
    systemctl stop "$ZAPRET_SERVICE" || restored=0
    cp -a "$backup/config" "$CFG" || restored=0
    if [ -f "$backup/exclude" ]; then
      cp -a "$backup/exclude" "$EXCL" || restored=0
    else
      rm -f -- "$EXCL" || restored=0
    fi
    if [ "$restored" = 0 ]; then
      echo "Не удалось восстановить исходные файлы или остановить сервис" >&2
      rc=1
    elif [ "$was_active" = 1 ] && zapret2_wan && zapret2_scope "$CFG" check; then
      systemctl start "$ZAPRET_SERVICE" || rc=1
    fi
  fi
  rm -f -- "$EXCL_NEW"
  # Бэкап — наш собственный каталог рядом с CFG (mktemp -d "${CFG}.omavpn-backup.XXXXXXXX").
  # Удаляем только его и только по этому шаблону: CFG и чужие файлы не трогаем.
  # Если откат не удался (restored=0), каталог — единственная копия исходников:
  # оставляем и говорим, где он.
  case "$backup" in
    "$CFG".omavpn-backup.*)
      if [ "$committed" = 1 ] || [ "$restored" = 1 ]; then
        [ -d "$backup" ] && { rm -rf -- "$backup" || true; }
      else
        echo "Откат неполный — бэкап оставлен: $backup" >&2
      fi ;;
  esac
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
python3 - "$USER_HOME" > "$EXCL_NEW" <<'PY'
import ipaddress, json, socket, sys
home = sys.argv[1]
try:
    data = json.load(open(f"{home}/.cache/omavpn/sub.json"))
except (OSError, ValueError):
    sys.exit(0)
configs = data.get("configs") if isinstance(data, dict) else data
PROXY = {"vless", "vmess", "trojan", "shadowsocks", "hysteria2", "wireguard"}
ips = set()
for cfg in configs or []:
    for out in cfg.get("outbounds", []) or []:
        if out.get("protocol") not in PROXY:
            continue
        settings = out.get("settings", {}) or {}
        for key in ("vnext", "servers"):
            for item in settings.get(key, []) or []:
                addr = item.get("address") or item.get("server")
                if not addr:
                    continue
                try:
                    ip = ipaddress.ip_address(addr)
                    ips.add(f"{ip}/{32 if ip.version == 4 else 128}")
                except ValueError:
                    try:
                        for res in socket.getaddrinfo(addr, None, socket.AF_INET):
                            ips.add(res[4][0] + "/32")
                    except OSError:
                        pass
print("\n".join(sorted(ips)))
PY
EXCL_COUNT=$(grep -c . "$EXCL_NEW" 2>/dev/null || true)
if [ "${EXCL_COUNT:-0}" -eq 0 ]; then
  cat >&2 <<EOF
ОШИБКА: не удалось определить ни одного адреса серверов omavpn — исключать из
         zapret нечего. Это не «0 адресов исключено», а поломка: без исключений
         zapret начнёт десинхронизировать рукопожатие собственного туннеля и VPN
         перестанет работать.

  Причины, по которым так бывает:
    * нет ~/.cache/omavpn/sub.json      -> сначала: omavpn update
    * серверы заданы доменами и DNS их не разрешил -> проверь сеть и
      /etc/resolv.conf, затем повтори
    * в подписке нет outbound'ов vless/vmess/trojan/shadowsocks/hysteria2/wireguard

  Конфиг и исключения не изменены, zapret2 не перезапущен.
EOF
  exit 1
fi
zapret2_wan || { echo "Физический WAN пропал до настройки" >&2; exit 1; }
saved="$(mktemp -d "${CFG}.omavpn-backup.XXXXXXXX")"
cp -a "$CFG" "$saved/config"
if [ -f "$EXCL" ]; then cp -a "$EXCL" "$saved/exclude"; fi
if systemctl is-active --quiet "$ZAPRET_SERVICE"; then was_active=1; fi
backup="$saved"
zapret2_scope "$CFG" setup
# Список доменов мог стереть pacman -Syu: без него hostlist пуст и обход
# молча не работает. Best-effort — запись списка не повод валить настройку.
zapret2_hosts_write || echo "[!] не удалось записать hostlist zapret2" >&2
if [ -f "$backup/exclude" ]; then
  awk '!seen[$0]++' "$backup/exclude" "$EXCL_NEW" > "$EXCL"
else
  install -m 0644 "$EXCL_NEW" "$EXCL"
fi
echo "    $EXCL_COUNT адресов исключено"

echo "==> Перезапуск zapret2: IPv4=${WAN4:-нет}, IPv6=${WAN6:-нет}"
if ! zapret2_wan || ! zapret2_scope "$CFG" check ||
   ! systemctl restart "$ZAPRET_SERVICE" || ! systemctl is-active --quiet "$ZAPRET_SERVICE" ||
   ! zapret2_wan || ! zapret2_scope "$CFG" check; then
  echo "Не удалось запустить zapret2 на подтверждённом WAN" >&2
  exit 1
fi
committed=1
if [ "${ZAPRET2_MIGRATION:-0}" != 1 ]; then
  flock -u 9
  if [ "${1:-}" = --adopt-zapret2 ]; then
    write_adopted_state
  fi
fi

# Автоподбор стратегии — только для zapret2: у него есть blockcheck2 и маркеры
# <HOSTLIST>. Отключается через ZAPRET2_STRATEGY_INSTALL=0 (например, когда
# стратегией управляют вручную).
if [ "${ZAPRET_VERSION:-}" = 2 ] && [ "${ZAPRET2_STRATEGY_INSTALL:-1}" = 1 ] \
   && [ -f "$_HERE/zapret2-strategy-install.sh" ]; then
  echo "==> Автоподбор стратегии zapret2 (таймер + NM-хук)"
  bash "$_HERE/zapret2-strategy-install.sh" \
    || echo "[!] автоподбор не установился — повтори вручную: sudo bash $_HERE/zapret2-strategy-install.sh"
fi

echo "==> Готово"

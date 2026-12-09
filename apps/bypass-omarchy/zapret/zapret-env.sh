#!/usr/bin/env bash
# zapret-env.sh — единое определение версии zapret для всех скриптов omavpn.
#
# Подключать так (после set -euo pipefail):
#   _HERE="$(cd "$(dirname "$0")" && pwd)"
#   . "$_HERE/zapret-env.sh"
#
# Приоритет — zapret2 (bol-van/zapret2, ядро nfqws2): если есть /opt/zapret2,
# работаем с ним. Иначе — классический zapret1 (/opt/zapret, nfqws). Имена
# IFACE_WAN / MODE_FILTER / INIT_APPLY_FW в обеих версиях совпадают; различаются
# каталог, файл конфига, переменные стратегии/включения, юнит и бинарь.
#
# Переопределения (тесты/ops): ZAPRET_FORCE_VERSION=2|1, ZAPRET_DIR_OVERRIDE=<dir>.

_zapret_v2() {
  ZAPRET_VERSION=2
  ZAPRET_DIR=/opt/zapret2
  ZAPRET_SERVICE=zapret2.service
  ZAPRET_OPT_VAR=NFQWS2_OPT
  ZAPRET_ENABLE_VAR=NFQWS2_ENABLE
  NFQWS_BIN=nfqws2
  ZAPRET_BLOCKCHECK="$ZAPRET_DIR/blockcheck2.sh"
}
_zapret_v1() {
  ZAPRET_VERSION=1
  ZAPRET_DIR=/opt/zapret
  ZAPRET_SERVICE=zapret.service
  ZAPRET_OPT_VAR=NFQWS_OPT
  ZAPRET_ENABLE_VAR=NFQWS_ENABLE
  NFQWS_BIN=nfqws
  ZAPRET_BLOCKCHECK="$ZAPRET_DIR/blockcheck.sh"
}

case "${ZAPRET_FORCE_VERSION:-}" in
  2) _zapret_v2 ;;
  1) _zapret_v1 ;;
  *)
    if [ -d /opt/zapret2 ] || [ -e /opt/zapret2/config ]; then
      _zapret_v2
    else
      _zapret_v1
    fi
    ;;
esac

# Ручное переопределение каталога (нестандартная установка).
[ -n "${ZAPRET_DIR_OVERRIDE:-}" ] && ZAPRET_DIR="$ZAPRET_DIR_OVERRIDE"

ZAPRET_CONFIG="$ZAPRET_DIR/config"
ZAPRET_FAKE="$ZAPRET_DIR/files/fake"
ZAPRET_GOOGLE="$ZAPRET_DIR/ipset/list-google.txt"
ZAPRET_ULIST="$ZAPRET_DIR/ipset/zapret-hosts-user.txt"
ZAPRET_EXCLUDE="$ZAPRET_DIR/ipset/zapret-ip-exclude.txt"

export ZAPRET_VERSION ZAPRET_DIR ZAPRET_CONFIG ZAPRET_SERVICE ZAPRET_OPT_VAR \
       ZAPRET_ENABLE_VAR NFQWS_BIN ZAPRET_BLOCKCHECK ZAPRET_FAKE ZAPRET_GOOGLE \
       ZAPRET_ULIST ZAPRET_EXCLUDE

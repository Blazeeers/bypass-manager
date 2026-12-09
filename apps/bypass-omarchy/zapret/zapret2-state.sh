# zapret2-state.sh — детект версий zapret и состояние установки/миграции.
#
# Файл только с определениями: подключать после set -euo pipefail, ничего не
# выполняет и не меняет при source.
#
#   . "$_HERE/zapret2-state.sh"
#
# Что здесь:
#   * детект legacy zapret1 (пакет, /opt/zapret, zapret.service, nfqws) и
#     legacy-автотюна (юниты zapret-autotune.*, NM-хук 90-zapret-autotune);
#   * детект zapret2 (/opt/zapret2, zapret2.service, пакет zapret2-bin/zapret2)
#     и нашей управляемости (метка в config или marker-файл из zapret2-wan.sh);
#   * системное состояние /etc/omavpn/zapret2.install-state (root:root 0644,
#     атомарная запись) — переживает перезагрузку;
#   * пользовательский кэш ~/.cache/omavpn/zapret2-install.json — попытки и
#     суточный cooldown после неудачи.
#
# Для тестов переопределяются: ZAPRET2_STATE_DIR, ZAPRET_DIR_OVERRIDE,
# ZAPRET1_DIR_OVERRIDE, Z2_UNIT_DIRS, Z2_NM_DIR, Z2_AUTOTUNE_CONF, Z2_CACHE_DIR,
# Z2_PACMAN, Z2_PGREP, Z2_NOW.

_Z2_STATE_HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=/dev/null
. "$_Z2_STATE_HERE/zapret2-wan.sh"

# Каталог zapret2 — тот же override, что у zapret-env.sh, чтобы тесты и ops
# указывали одну нестандартную установку.
ZAPRET2_DIR="${ZAPRET2_DIR:-${ZAPRET_DIR_OVERRIDE:-/opt/zapret2}}"
ZAPRET1_DIR="${ZAPRET1_DIR:-${ZAPRET1_DIR_OVERRIDE:-/opt/zapret}}"
Z2_UNIT_DIRS="${Z2_UNIT_DIRS:-/etc/systemd/system:/usr/lib/systemd/system:/usr/local/lib/systemd/system}"
Z2_NM_DIR="${Z2_NM_DIR:-/etc/NetworkManager/dispatcher.d}"
Z2_AUTOTUNE_CONF="${Z2_AUTOTUNE_CONF:-/etc/zapret-autotune.conf}"
Z2_PACMAN="${Z2_PACMAN:-pacman}"
Z2_PGREP="${Z2_PGREP:-pgrep}"
Z2_CACHE_DIR="${Z2_CACHE_DIR:-${XDG_CACHE_HOME:-${HOME:-/root}/.cache}/omavpn}"
Z2_COOLDOWN_SECONDS="${Z2_COOLDOWN_SECONDS:-86400}"

Z2_PHASES="pending installed adopted migrated failed foreign"
Z2_STATE_KEYS="phase reason package version ts backup rollback"

# --- пакеты и юниты ---------------------------------------------------------

z2_pkg_installed() { "$Z2_PACMAN" -Qq "$1" >/dev/null 2>&1; }

z2_pkg_version() { # $1 — имя пакета, печатает версию
  local out
  out="$("$Z2_PACMAN" -Q "$1" 2>/dev/null)" || return 1
  case "$out" in
    "$1 "*) printf '%s\n' "${out#* }" ;;
    *) return 1 ;;
  esac
}

# Первый существующий файл юнита из Z2_UNIT_DIRS (без systemctl: детект должен
# работать и без dbus, и в тестах).
z2_find_unit() { # $1 — имя юнита
  local name="$1" dir
  local IFS=:
  for dir in $Z2_UNIT_DIRS; do
    [ -n "$dir" ] || continue
    if [ -e "$dir/$name" ]; then
      printf '%s\n' "$dir/$name"
      return 0
    fi
  done
  return 1
}

# --- zapret1 ----------------------------------------------------------------

z2_legacy_package() {
  local p
  for p in zapret-git zapret; do
    if z2_pkg_installed "$p"; then printf '%s\n' "$p"; return 0; fi
  done
  return 1
}

z2_legacy_dir() { [ -d "$ZAPRET1_DIR" ]; }

z2_legacy_unit() { z2_find_unit zapret.service; }

z2_legacy_process() { "$Z2_PGREP" -x nfqws >/dev/null 2>&1; }

z2_autotune_units() {
  local u found=1
  for u in zapret-autotune.timer zapret-autotune.service; do
    if z2_find_unit "$u" >/dev/null; then printf '%s\n' "$u"; found=0; fi
  done
  return "$found"
}

z2_autotune_hook() {
  local hook="$Z2_NM_DIR/90-zapret-autotune"
  [ -e "$hook" ] && printf '%s\n' "$hook"
}

z2_autotune_any() {
  z2_autotune_units >/dev/null 2>&1 || z2_autotune_hook >/dev/null 2>&1
}

# Любой след zapret1 — повод считать ситуацию апгрейдом, а не чужой установкой.
z2_legacy_any() {
  z2_legacy_package >/dev/null 2>&1 || z2_legacy_dir || \
    z2_legacy_unit >/dev/null 2>&1 || z2_legacy_process || z2_autotune_any
}

# --- zapret2 ----------------------------------------------------------------

z2_config() { printf '%s\n' "${ZAPRET_CONFIG:-$ZAPRET2_DIR/config}"; }

z2_marker_file() { zapret2_marker_file; }

z2_has_marker() { [ -f "$(zapret2_marker_file)" ]; }

z2_zapret2_dir() { [ -d "$ZAPRET2_DIR" ] || [ -e "$ZAPRET2_DIR/config" ]; }

z2_zapret2_unit() { z2_find_unit zapret2.service; }

z2_zapret2_package() {
  local p
  for p in zapret2-bin zapret2; do
    if z2_pkg_installed "$p"; then printf '%s\n' "$p"; return 0; fi
  done
  return 1
}

z2_zapret2_any() {
  z2_zapret2_dir || z2_zapret2_unit >/dev/null 2>&1 || \
    z2_zapret2_package >/dev/null 2>&1
}

# Наш ли конфиг: метка внутри файла или marker-файл, указывающий на него.
# Проверка идёт в подоболочке, чтобы не перетирать ZAPRET_VERSION вызывающего.
z2_managed_config() {
  local cfg
  cfg="$(z2_config)"
  (
    ZAPRET_VERSION=2
    export ZAPRET_VERSION
    zapret2_managed "$cfg" || zapret2_adopted "$cfg"
  )
}

# Чужой zapret2: он есть, наш — нет, а zapret1 рядом не найден. Такую установку
# не трогаем совсем (ни config, ни юниты, ни пакет).
z2_foreign() {
  z2_managed_config && return 1
  z2_zapret2_any || return 1
  z2_legacy_any && return 1
  ! z2_has_marker
}

# --- системное состояние ----------------------------------------------------

z2_state_file() { printf '%s/zapret2.install-state\n' "$ZAPRET2_STATE_DIR"; }

z2_phase_valid() {
  local p
  for p in $Z2_PHASES; do [ "$1" = "$p" ] && return 0; done
  return 1
}

z2_state_key_valid() {
  local k
  for k in $Z2_STATE_KEYS; do [ "$1" = "$k" ] && return 0; done
  return 1
}

# Чтение одного поля. Нет файла — код 1; неизвестный ключ — код 2.
z2_state_get() {
  local file
  z2_state_key_valid "${1:-}" || return 2
  file="$(z2_state_file)"
  [ -f "$file" ] || return 1
  sed -n "s/^$1=//p" "$file" | head -n1
}

z2_state_phase() {
  local p
  p="$(z2_state_get phase 2>/dev/null)" || p=""
  printf '%s\n' "$p"
}

# Атомарная запись состояния. Пустые аргументы допустимы. Невалидная фаза или
# значение rollback — отказ без изменения файла.
z2_state_write() { # phase reason package version backup rollback
  local phase="${1:-}" reason="${2:-}" package="${3:-}" version="${4:-}"
  local backup="${5:-}" rollback="${6:-}" dir file tmp
  z2_phase_valid "$phase" || { echo "zapret2-state: недопустимая фаза: $phase" >&2; return 2; }
  case "$rollback" in
    ""|ok|failed) ;;
    *) echo "zapret2-state: недопустимый rollback: $rollback" >&2; return 2 ;;
  esac
  # Одна строка на поле: переводы строк в reason ломают разбор.
  reason="${reason//$'\n'/ }"
  version="${version//$'\n'/ }"
  dir="$(dirname "$(z2_state_file)")"
  mkdir -p "$dir" || return 1
  tmp="$(mktemp "$dir/.zapret2.install-state.XXXXXX")" || return 1
  {
    printf 'phase=%s\n' "$phase"
    printf 'reason=%s\n' "$reason"
    printf 'package=%s\n' "$package"
    printf 'version=%s\n' "$version"
    printf 'ts=%s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
    printf 'backup=%s\n' "$backup"
    printf 'rollback=%s\n' "$rollback"
  } >"$tmp" || { rm -f -- "$tmp"; return 1; }
  chmod 0644 "$tmp" 2>/dev/null || true
  if [ "$(id -u 2>/dev/null || echo 1)" = 0 ]; then
    chown root:root "$tmp" 2>/dev/null || true
  fi
  mv -f -- "$tmp" "$(z2_state_file)" || { rm -f -- "$tmp"; return 1; }
  return 0
}

# --- пользовательский кэш ---------------------------------------------------

z2_user_state_file() { printf '%s/zapret2-install.json\n' "$Z2_CACHE_DIR"; }

# Значения по умолчанию; читается и как текст (true/false — строчными).
z2_user_state_get() {
  local file
  file="$(z2_user_state_file)"
  [ -f "$file" ] || {
    case "${1:-}" in
      deferred|needs_user) printf 'false\n' ;;
      *) printf '0\n' ;;
    esac
    return 0
  }
  python3 - "$file" "${1:-}" <<'PY'
import json, sys
path, key = sys.argv[1:3]
defaults = {"last_attempt": 0, "deferred": False, "needs_user": False,
            "attempts": 0, "cooldown_until": 0}
try:
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
except (OSError, ValueError):
    data = {}
if not isinstance(data, dict):
    data = {}
value = data.get(key, defaults.get(key, ""))
if isinstance(value, bool):
    print("true" if value else "false")
else:
    print(value)
PY
}

# Запись набора key=value поверх существующего файла (атомарно). Булевы и
# числовые поля приводятся к типу; прочие значения — строки.
z2_user_state_update() {
  local file dir
  file="$(z2_user_state_file)"
  dir="$(dirname "$file")"
  mkdir -p "$dir" || return 1
  python3 - "$file" "$@" <<'PY'
import json, os, sys, tempfile
path = sys.argv[1]
pairs = dict(item.split("=", 1) for item in sys.argv[2:] if "=" in item)
try:
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
except (OSError, ValueError):
    data = {}
if not isinstance(data, dict):
    data = {}
for key, value in pairs.items():
    if key in ("deferred", "needs_user"):
        value = value.lower() in ("1", "true", "yes")
    elif key in ("last_attempt", "attempts", "cooldown_until"):
        value = int(value)
    data[key] = value
fd, tmp = tempfile.mkstemp(dir=os.path.dirname(path), prefix=".zapret2-install.")
try:
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(data, handle, sort_keys=True)
        handle.write("\n")
    os.replace(tmp, path)
finally:
    if os.path.exists(tmp):
        os.unlink(tmp)
PY
}

z2_now() { printf '%s\n' "${Z2_NOW:-$(date +%s)}"; }

# 0 — попытку делать можно; 1 — суточный cooldown после неудачи ещё идёт.
z2_user_may_attempt() {
  local until
  until="$(z2_user_state_get cooldown_until 2>/dev/null)" || return 0
  case "$until" in ''|*[!0-9]*) return 0 ;; esac
  [ "$until" -le "$(z2_now)" ]
}

z2_user_note_attempt() {
  local attempts now
  attempts="$(z2_user_state_get attempts 2>/dev/null)" || attempts=0
  case "$attempts" in ''|*[!0-9]*) attempts=0 ;; esac
  now="$(z2_now)"
  z2_user_state_update "last_attempt=$now" "attempts=$((attempts + 1))" "deferred=false"
}

z2_user_note_failure() { # $1 — нужен ли пользователь (true/false)
  local now until
  now="$(z2_now)"
  until=$((now + Z2_COOLDOWN_SECONDS))
  z2_user_state_update "cooldown_until=$until" "needs_user=${1:-false}" "deferred=false"
}

z2_user_note_success() {
  z2_user_state_update "cooldown_until=0" "needs_user=false" "deferred=false"
}

z2_user_note_deferred() { z2_user_state_update "deferred=true"; }

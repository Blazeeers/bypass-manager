#!/usr/bin/env bash
# Установка omavpn: статические бинари Xray + sing-box, CLI, плагин панели Omarchy.
# root нужен ровно для одной собранной операции: root-owned бинарники в
# /usr/local/libexec/omavpn (omavpn/xray/sing-box), setcap на sing-box (TUN),
# два системных хука (NetworkManager и system-sleep — только триггерят user-юнит
# пересборки TUN) и polkit-правило для интерфейса omavpn0. Всё остальное —
# от обычного пользователя.
set -euo pipefail

# Установщик — пользовательский: всё, что не требует root, пишется в $HOME, а
# root-часть он сам запрашивает точечно (sudo -n/pkexec). Под sudo HOME=/root,
# поэтому CLI, lib и панель уехали бы в /root и остались невидимы пользователю,
# а установка при этом отрапортовала бы успех. OMAVPN_ALLOW_ROOT=1 — обход для
# тестов и контейнеров, где «пользователя» нет.
if [ "$(id -u 2>/dev/null)" = 0 ] && [ "${OMAVPN_ALLOW_ROOT:-0}" != 1 ]; then
  cat >&2 <<'EOF'
Не запускай установщик через sudo: пользовательская часть уедет в /root, а CLI и панель останутся старыми. Останови агент и запусти от своего пользователя: systemctl --user stop omavpn-agent.service && ./install.sh. Root-пароль установщик спросит сам.

(OMAVPN_ALLOW_ROOT=1 — аварийный обход для тестов и контейнеров.)
EOF
  exit 1
fi

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOME_DIR="${HOME:?}"
SHARE="$HOME_DIR/.local/share/omavpn"
BIN_DIR="$SHARE/bin"
LOCAL_BIN="$HOME_DIR/.local/bin"
PLUGIN_ID="io.github.blazeeers.omavpn"
PLUGIN_DIR="$HOME_DIR/.config/omarchy/plugins/$PLUGIN_ID"

say() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[!]\033[0m %s\n' "$*"; }

usage() {
  cat <<EOF
Установка omavpn (обходы: Xray + sing-box, CLI, агент, панель Omarchy).

  ./install.sh                полная установка: бинари, CLI, агент, панель,
                              хуки, юниты и таймеры. Root — один запрос:
                              root-owned бинарники, setcap, хуки, polkit.
  ./install.sh --plugin-only  только QML-панель в $PLUGIN_DIR.
                              Без root (sudo/pkexec/setcap), без бинарей, агента,
                              CLI, lib, хуков, юнитов и таймеров. Алиас: --no-root.
  ./install.sh --no-zapret2   не ставить zapret2-bin и не мигрировать zapret1.
                              Всё остальное устанавливается как обычно.
  ./install.sh --help         эта справка.
EOF
}

# Режим выбирается до любых проверок зависимостей и записей: --plugin-only не
# должен требовать curl/jq и тем более трогать VPN-часть.
PLUGIN_ONLY=0
SKIP_ZAPRET2=0
while [ $# -gt 0 ]; do
  case "$1" in
    --plugin-only|--no-root) PLUGIN_ONLY=1 ;;
    --no-zapret2) SKIP_ZAPRET2=1 ;;
    -h|--help) usage; exit 0 ;;
    *) printf 'Неизвестный аргумент: %s\n\n' "$1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

# Готовность агента — это ответ по RPC, а не «юнит active». У юнита Type=simple
# active выставляется до открытия сокета, поэтому одна проверка status через
# фиксированную паузу давала ложный отказ на медленном старте. Ждём ограниченно
# по общему дедлайну; status.get — только чтение, VPN не поднимает.
agent_status() {
  timeout 5 "$LOCAL_BIN/omavpnctl" status >/dev/null 2>&1
}
wait_agent_ready() { # $1 — общий дедлайн в секундах (по умолчанию 20)
  local deadline=$((SECONDS + ${1:-20}))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ -x "$LOCAL_BIN/omavpnctl" ] && agent_status; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# Установка QML-плагина. Раньше ошибки rescan/enable/move подавлялись `|| true`,
# и установщик говорил «Готово» даже когда виджет не встал. Теперь причина
# складывается в PANEL_FAIL (глобальная: по ней итог и блокировка таймеров).
PANEL_FAIL=""
# Root-часть (root-owned бинарники, caps, хуки, polkit) не выполнена. Без caps
# TUN не поднимется, поэтому это провал установки, а не «просто предупреждение».
ROOT_FAIL=""
# Файлы плагина легли на диск (ещё не значит «включён»): по этому флагу
# --plugin-only отличает «не скопировал» от «скопировал, но оболочка не приняла».
PLUGIN_COPIED=0
install_panel_plugin() {
  local src="$HERE/shell-plugin/bypass-status" out
  PANEL_FAIL=""
  PLUGIN_COPIED=0
  if [ ! -d "$src" ]; then
    PANEL_FAIL="каталог shell-plugin/bypass-status не найден"
    return 1
  fi
  say "Устанавливаю плагин панели ($PLUGIN_ID — виджет «Обходы»)…"
  if ! mkdir -p "$PLUGIN_DIR/icons" "$PLUGIN_DIR/components" "$PLUGIN_DIR/pages"; then
    PANEL_FAIL="не удалось создать $PLUGIN_DIR"
    return 1
  fi
  # Полный набор v4: вход PanelV4 -> AppPanel -> components/pages + иконки.
  local files=(
    "$src/PanelV4.qml"
    "$src/components/." "$src/pages/."
  )
  local file
  for file in "${files[@]}"; do
    if [ ! -e "$file" ]; then
      PANEL_FAIL="в плагине нет $file"
      return 1
    fi
  done
  if ! cp -f "$src/PanelV4.qml" "$PLUGIN_DIR/" \
     || ! cp -rf "$src/components/." "$PLUGIN_DIR/components/" \
     || ! cp -rf "$src/pages/." "$PLUGIN_DIR/pages/"; then
    PANEL_FAIL="не удалось скопировать файлы плагина в $PLUGIN_DIR"
    return 1
  fi
  shopt -s nullglob
  local icons=("$src/icons/"*.png)
  shopt -u nullglob
  if [ ${#icons[@]} -gt 0 ] && ! cp -f "${icons[@]}" "$PLUGIN_DIR/icons/"; then
    PANEL_FAIL="не удалось скопировать иконки плагина"
    return 1
  fi
  if [ -f "$HERE/manifest.json" ]; then
    # Корневой манифест указывает entryPoints.barWidget = PanelV4.qml.
    if ! cp -f "$HERE/manifest.json" "$PLUGIN_DIR/manifest.json"; then
      PANEL_FAIL="не удалось поставить manifest.json плагина"
      return 1
    fi
  else
    PANEL_FAIL="в корне проекта нет manifest.json"
    return 1
  fi
  PLUGIN_COPIED=1
  if ! command -v omarchy-shell >/dev/null 2>&1; then
    PANEL_FAIL="omarchy-shell не найден — плагин не включён"
    return 1
  fi
  if ! out="$(omarchy-shell shell rescanPlugins 2>&1)"; then
    PANEL_FAIL="omarchy-shell shell rescanPlugins: ${out:-ошибка без текста}"
    return 1
  fi
  if ! command -v omarchy >/dev/null 2>&1; then
    PANEL_FAIL="omarchy не найден — плагин не включён"
    return 1
  fi
  if ! out="$(omarchy plugin enable "$PLUGIN_ID" 2>&1)"; then
    PANEL_FAIL="omarchy plugin enable $PLUGIN_ID: ${out:-ошибка без текста}"
    return 1
  fi
  if ! out="$(omarchy bar move "$PLUGIN_ID" --section right 2>&1)"; then
    PANEL_FAIL="omarchy bar move $PLUGIN_ID: ${out:-ошибка без текста}"
    return 1
  fi
  return 0
}

# --- Режим «только панель» ---------------------------------------------------
# Ставит ровно QML-виджет и завершается: ни sudo/pkexec/setcap, ни бинарей,
# ни агента, ни CLI/lib, ни хуков, ни юнитов и таймеров. Ранний выход — до
# проверки зависимостей и до любых записей в ~/.local.
if [ "$PLUGIN_ONLY" = 1 ]; then
  if install_panel_plugin; then
    cat <<EOF

Готово: панель «Обходы» поставлена и включена ($PLUGIN_ID).

VPN-часть НЕ устанавливалась: --plugin-only не трогает Xray, sing-box, агент,
omavpnctl, omavpn_core, хуки, юниты и таймеры. Если VPN ещё не стоит, полная
установка:
  ./install.sh
EOF
    exit 0
  fi
  # Не ложный успех: файлы могли лечь, но без omarchy-команд плагин не включён
  # и в баре не появится. Это по-прежнему ошибка (rc=1), с путём ручного шага.
  if [ "$PLUGIN_COPIED" = 1 ]; then
    cat >&2 <<EOF

Плагин скопирован в $PLUGIN_DIR, но не включён: $PANEL_FAIL

Включите вручную (когда оболочка доступна):
  omarchy plugin enable $PLUGIN_ID
  omarchy bar move $PLUGIN_ID --section right
или перезапустите оболочку: omarchy restart shell

VPN-часть не устанавливалась: --plugin-only. Полная установка: ./install.sh
EOF
  else
    cat >&2 <<EOF

Плагин НЕ установлен: $PANEL_FAIL

VPN-часть не устанавливалась: --plugin-only. Полная установка: ./install.sh
EOF
  fi
  exit 1
fi

# Юнит systemd пишем только если содержимое изменилось: раньше `cat >` каждый
# раз затирал файл, и правки пользователя (интервал в таймере, Environment=)
# пропадали молча. Изменённый юнит сохраняем рядом как .bak — так видно, что
# установщик переписал непустой файл, и есть откуда вернуть свои строки.
write_unit() { # $1 — путь юнита, stdin — новое содержимое
  local path="$1" new
  new="$(mktemp)"
  cat >"$new"
  if [ -f "$path" ]; then
    if cmp -s "$new" "$path"; then
      rm -f "$new"
      return 0
    fi
    cp -p "$path" "$path.bak"
    warn "$(basename "$path") отличался от шаблона — прежняя версия в $path.bak"
  fi
  install -m 0644 "$new" "$path"
  rm -f "$new"
}

# Скрипт из бандла в установленную раскладку. Режим — по shebang: с `#!` это
# команда (0755), без него — source-only (0644). Равное содержимое не
# перезаписываем: повторный install.sh не должен дёргать mtime и плодить копии.
write_script() { # $1 — источник, $2 — цель
  local src="$1" dest="$2" mode=0644
  if head -n 1 "$src" 2>/dev/null | grep -q '^#!'; then
    mode=0755
  fi
  if [ -f "$dest" ] && cmp -s "$src" "$dest"; then
    return 0
  fi
  install -m "$mode" "$src" "$dest"
}

verify_sha256() { # $1 — файл, $2 — ожидаемый sha256, $3 — имя
  if [ -z "$2" ]; then
    echo "Нет sha256 для $3. Задай XRAY_SHA256/SB_SHA256 для своей версии и повтори."
    exit 1
  fi
  local got
  got="$(sha256sum "$1" | awk '{print $1}')"
  if [ "$got" != "$2" ]; then
    echo "ОШИБКА: sha256 не совпал для $3"
    echo "  ожидалось: $2"
    echo "  получено:  $got"
    exit 1
  fi
  say "sha256 $3 — ок"
}

# Пины компонентов — из манифеста bypass-manager (единый источник правды,
# фаза 1 шаг C, D-019): bin/manifest-read.py ищет манифест вверх по дереву
# (монорепо) или берёт $BYPASS_MANAGER_MANIFEST. Переопределения окружения
# (XRAY_VER, SB_VER, *_SHA256, *_URL) всегда приоритетнее. Нет манифеста или
# хеши TODO — отказ (§5.2.1); неизвестная архитектура (rc=2) — MAN_* пустеют,
# и блок assets-by-arch откатывается на ручное переопределение.
MAN_XRAY_VER=""; MAN_XRAY_SHA256=""; MAN_XRAY_ASSET=""
MAN_SB_VER=""; MAN_SB_SHA256=""; MAN_SB_ASSET=""
if command -v python3 >/dev/null 2>&1; then
  _omv_dir="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
  _omv_pins="$(python3 "$_omv_dir/bin/manifest-read.py" 2>&1)" \
    && _omv_rc=0 || _omv_rc=$?
  if [ "$_omv_rc" -eq 0 ]; then
    eval "$_omv_pins"
  elif [ "$_omv_rc" -ne 2 ]; then
    echo "$_omv_pins" >&2
    exit "$_omv_rc"
  fi
fi

# Архитектура разрешается только для полной установки: --help и --plugin-only
# вышли выше и от uname не зависят. Блок между маркерами разбирает
# tests/test_install_arch_assets.py — его границы не сдвигать без теста.
XRAY_VER="${XRAY_VER:-${MAN_XRAY_VER:-26.3.27}}"
SB_VER="${SB_VER:-${MAN_SB_VER:-1.14.1}}"
# Xray и sing-box публикуют отдельный ассет на каждую архитектуру. Раньше здесь
# были жёстко прописаны amd64-файлы, и на aarch64 (Asahi) установщик молча
# ставил x86-бинарники, которые не запускаются.
# >>> assets-by-arch
case "$(uname -m 2>/dev/null || echo unknown)" in
  x86_64|amd64)
    XRAY_ASSET="${MAN_XRAY_ASSET:-Xray-linux-64.zip}"
    # Имя ассета sing-box содержит версию: имя манифеста применяем, только
    # если версия тоже из манифеста (env-переопределение SB_VER строит имя
    # само) — иначе URL уедет в 404. Манифест применяется как единое целое.
    if [ -n "${MAN_SB_ASSET:-}" ] && [ "$SB_VER" = "${MAN_SB_VER:-}" ]; then
      SB_ASSET="$MAN_SB_ASSET"
    else
      SB_ASSET="sing-box-${SB_VER}-linux-amd64.tar.gz"
    fi
    _xray_sha="${MAN_XRAY_SHA256:-23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae}"
    _sb_sha="${MAN_SB_SHA256:-12cb2816b52febb356f6a885b740cc8758c3f30b8ae0ca8edba80f0d2d35343f}"
    ;;
  aarch64|arm64)
    XRAY_ASSET="${MAN_XRAY_ASSET:-Xray-linux-arm64-v8a.zip}"
    if [ -n "${MAN_SB_ASSET:-}" ] && [ "$SB_VER" = "${MAN_SB_VER:-}" ]; then
      SB_ASSET="$MAN_SB_ASSET"
    else
      SB_ASSET="sing-box-${SB_VER}-linux-arm64.tar.gz"
    fi
    _xray_sha="${MAN_XRAY_SHA256:-4d30283ae614e3057f730f67cd088a42be6fdf91f8639d82cb69e48cde80413c}"
    _sb_sha="${MAN_SB_SHA256:-6060b42fa84c5dcaeae1799af7f61b0f1ae4855d9d5ddc9e02baba17154b3ae2}"
    ;;
  armv7l|armv7)
    XRAY_ASSET="${MAN_XRAY_ASSET:-Xray-linux-arm32-v7a.zip}"
    if [ -n "${MAN_SB_ASSET:-}" ] && [ "$SB_VER" = "${MAN_SB_VER:-}" ]; then
      SB_ASSET="$MAN_SB_ASSET"
    else
      SB_ASSET="sing-box-${SB_VER}-linux-armv7.tar.gz"
    fi
    _xray_sha="${MAN_XRAY_SHA256:-c7265ae13c63ca0241a037df4ef960ad37938c8a67d984cc08834b2cfdf5654b}"
    _sb_sha="${MAN_SB_SHA256:-f2c8af2e3576f40f8ab0d06e1d44840e4eb6bcf410ba8d42381781cb0d6fe41b}"
    ;;
  armv6l|armv6)
    XRAY_ASSET="${MAN_XRAY_ASSET:-Xray-linux-arm32-v6.zip}"
    if [ -n "${MAN_SB_ASSET:-}" ] && [ "$SB_VER" = "${MAN_SB_VER:-}" ]; then
      SB_ASSET="$MAN_SB_ASSET"
    else
      SB_ASSET="sing-box-${SB_VER}-linux-armv6.tar.gz"
    fi
    _xray_sha="${MAN_XRAY_SHA256:-0c6e751e2bba3f3ff09a793dd6a6bc45fd6fd89f49b49dfc0cf6d922dc123bec}"
    _sb_sha="${MAN_SB_SHA256:-62ab9ef6ae87deaf13f42c91f6a84f1c68fdd920f4e3e941b859da0a54a5c383}"
    ;;
  *)
    # Архитектура без готовых ассетов: установка имеет смысл, только если все
    # четыре значения заданы вручную. Раньше здесь стоял безусловный exit 1, и
    # обещанное в сообщении переопределение через env не работало.
    if [ -n "${XRAY_URL:-}" ] && [ -n "${XRAY_SHA256:-}" ] \
       && [ -n "${SB_URL:-}" ] && [ -n "${SB_SHA256:-}" ]; then
      # Для сообщений verify_sha256 достаточно имени файла из URL.
      XRAY_ASSET="${XRAY_URL##*/}"
      SB_ASSET="${SB_URL##*/}"
      _xray_sha=""
      _sb_sha=""
    elif ! command -v uname >/dev/null 2>&1; then
      # Отдельная причина: без uname архитектуру не определить, а «unknown»
      # в сообщении читается как неизвестная архитектура, а не как нет утилиты.
      echo "В PATH нет uname — не могу определить архитектуру машины." >&2
      echo "Поставь пакет с uname (coreutils) либо задай все четыре вручную:" >&2
      echo "  XRAY_URL, XRAY_SHA256, SB_URL, SB_SHA256" >&2
      exit 1
    else
      _arch="$(uname -m 2>/dev/null || echo unknown)"
      echo "Неподдерживаемая архитектура: $_arch." >&2
      echo "Готовые сборки есть для x86_64, aarch64, armv7 и armv6." >&2
      echo "Для остальных задай все четыре: XRAY_URL, XRAY_SHA256, SB_URL, SB_SHA256." >&2
      exit 1
    fi
    ;;
esac
# sha256 закреплённых артефактов. При смене версии задай и соответствующий хеш.
XRAY_SHA256="${XRAY_SHA256:-$_xray_sha}"
SB_SHA256="${SB_SHA256:-$_sb_sha}"
# URL собираются из ассета, но env важнее: так можно поставить свою сборку или
# гонять установку через зеркало, не правя скрипт.
XRAY_URL="${XRAY_URL:-https://github.com/XTLS/Xray-core/releases/download/v${XRAY_VER}/${XRAY_ASSET}}"
SB_URL="${SB_URL:-https://github.com/SagerNet/sing-box/releases/download/v${SB_VER}/${SB_ASSET}}"
# <<< assets-by-arch

for tool in curl python3 tar sha256sum jq ip flock; do
  command -v "$tool" >/dev/null || { echo "Нужен '$tool' в PATH"; exit 1; }
done

# --- Активный агент: остановить на время установки ---------------------------
# Подмена lib/CLI/юнита под работающим процессом оставляет в памяти старый код
# и делает поведение панели неопределённым. Отказывать нельзя: кнопка
# «обновить» в панели работает именно при живом агенте, и обновление из панели
# всегда упиралось в этот отказ. Поэтому установщик останавливает юнит сам и
# поднимает его обратно на выходе (trap EXIT — в том числе при сбое и Ctrl+C).
AGENT_UNIT_NAME="omavpn-agent.service"
AGENT_WAS_ACTIVE=0
agent_restore() {
  local rc=$?
  if [ "$AGENT_WAS_ACTIVE" = 1 ]; then
    # best-effort: код возврата установщика не меняем; повторный start после
    # штатного запуска агента в конце установки безвреден.
    systemctl --user start "$AGENT_UNIT_NAME" >/dev/null 2>&1 || \
      warn "Не удалось вернуть $AGENT_UNIT_NAME — запусти: systemctl --user start $AGENT_UNIT_NAME"
  fi
  return "$rc"
}
# INT/TERM не порождают EXIT-событие, поэтому гасим их обычным exit: тогда
# сработает общий trap и агент вернётся.
trap 'exit 130' INT
trap 'exit 143' TERM
trap agent_restore EXIT
if command -v systemctl >/dev/null 2>&1 \
   && systemctl --user is-active --quiet "$AGENT_UNIT_NAME" 2>/dev/null; then
  say "Останавливаю агент на время установки…"
  if ! systemctl --user stop "$AGENT_UNIT_NAME"; then
    warn "Не удалось остановить $AGENT_UNIT_NAME. Установщик ничего не меняет."
    warn "Остановите агент вручную и повторите:"
    warn "  systemctl --user stop $AGENT_UNIT_NAME && ./install.sh"
    exit 1
  fi
  AGENT_WAS_ACTIVE=1
fi
# Причина, по которой агент панели не поднялся. Пусто — всё хорошо. Проверяется
# в конце: если агент не active или status не отвечает, установка не имеет права
# сказать «Готово».
AGENT_FAIL=""
# getcap — только чтобы показать выданные caps и подсказать, что записать.
# Без него (нет libcap) установка не должна отказывать: caps ставятся setcap,
# а guard умеет жить без getcap и не считает это поломкой.
HAVE_GETCAP=0
if command -v getcap >/dev/null 2>&1; then
  HAVE_GETCAP=1
else
  warn "getcap не найден (libcap) — выданные caps не покажу; на работу TUN это не влияет"
fi

mkdir -p "$BIN_DIR" "$LOCAL_BIN" "$HOME_DIR/.config/omavpn" "$HOME_DIR/.local/state/omavpn" "$HOME_DIR/.cache/omavpn"

# --- Xray -------------------------------------------------------------------
# Ядро живёт в пользовательском BIN_DIR: его обновляет панель, и именно его
# запускает bin/omavpn. Повторный install (в том числе FORCE=1 из
# самообновления) не должен понижать установленное ядро до закреплённого в
# этом архиве: свежее могла поставить панель.
XRAY_INSTALLED_VER=""
if [ -x "$BIN_DIR/xray" ]; then
  XRAY_INSTALLED_VER="$(timeout 5 "$BIN_DIR/xray" version 2>/dev/null \
    | head -n 1 | grep -oE '[0-9]+(\.[0-9]+)+' | head -n 1 || true)"
fi
# $1 новее $2? sort -V понимает «26.11.9» > «26.3.27».
version_gt() {
  [ "$1" = "$2" ] && return 1
  [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n 1)" = "$1" ]
}
if [ -x "$BIN_DIR/xray" ] && [ -z "${FORCE:-}" ]; then
  say "Xray уже установлен ($(timeout 5 "$BIN_DIR/xray" version 2>/dev/null | head -1))"
elif [ -n "$XRAY_INSTALLED_VER" ] && version_gt "$XRAY_INSTALLED_VER" "$XRAY_VER"; then
  say "Xray $XRAY_INSTALLED_VER новее закреплённого $XRAY_VER — оставляю установленный"
  warn "  прежнее ядро не понижаю; переустановить можно вручную из архива нужной версии"
else
  say "Скачиваю Xray…"
  TMP="$(mktemp -d)"
  curl -fL --retry 3 -o "$TMP/xray.zip" "$XRAY_URL"
  verify_sha256 "$TMP/xray.zip" "$XRAY_SHA256" "${XRAY_ASSET:-$XRAY_URL}"
  python3 - "$TMP/xray.zip" "$BIN_DIR" <<'PY'
import sys, zipfile, os, shutil, tempfile, time
zf = zipfile.ZipFile(sys.argv[1])
dest = sys.argv[2]
required = ("xray", "geosite.dat", "geoip.dat")

# Сначала только смотрим список членов: неполный архив не должен оставить
# установленным новый бинарник без гео-баз (смесь версий/незапускаемый xray).
members = {}
for name in zf.namelist():
    base = os.path.basename(name)
    if base in required and base not in members:
        members[base] = name
missing = [base for base in required if base not in members]
if missing:
    sys.exit("в архиве Xray нет полного комплекта: нет " + ", ".join(missing))

os.makedirs(dest, exist_ok=True)


def stage(member, base, mode):
    """Распаковать член во временный файл рядом с целью, ничего не публикуя."""
    fd, tmp = tempfile.mkstemp(prefix="." + base + ".stage-", dir=dest)
    try:
        with os.fdopen(fd, "wb") as dst, zf.open(member) as src:
            shutil.copyfileobj(src, dst)
        os.chmod(tmp, mode)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    return tmp


# Готовим ВСЕ три файла до замены: ошибка чтения/нехватка места при копировании
# базы не должна оставить новый xray со старыми dat (или наоборот).
staged = []
try:
    for base, mode in (("xray", 0o755), ("geosite.dat", 0o644), ("geoip.dat", 0o644)):
        staged.append((base, stage(members[base], base, mode)))

    # Публикация без окна «ядра нет»: прежний файл остаётся на месте до
    # атомарного os.replace(tmp, out). Бэкап — жёсткая ссылка на ту же иноду
    # (цель не исчезает); на ФС без hardlink (EXDEV/EPERM) — прежний rename.
    # Суффикс уникален, чтобы не затереть чужой leftover. Сбой на любом шаге
    # возвращает прежний комплект целиком.
    stamp = "%d-%d" % (os.getpid(), time.time_ns())
    backups = {}       # base -> (bak, hardlinked)
    published = []
    try:
        for base, _tmp in staged:
            out = os.path.join(dest, base)
            if not os.path.lexists(out):
                continue
            bak = "%s.omavpn-old-%s" % (out, stamp)
            linked = False
            if not os.path.islink(out):
                try:
                    os.link(out, bak)
                    linked = True
                except OSError:
                    linked = False
            if not linked:
                os.replace(out, bak)
            backups[base] = (bak, linked)
        for base, tmp in staged:
            os.replace(tmp, os.path.join(dest, base))
            published.append(base)
    except BaseException:
        for base in published:
            try:
                os.unlink(os.path.join(dest, base))
            except OSError as exc:
                print("omavpn: не удалось убрать новый %s: %s" % (base, exc),
                      file=sys.stderr)
        for base, (bak, _linked) in backups.items():
            out = os.path.join(dest, base)
            try:
                # Бэкап и цель — одна инода: публикация не состоялась.
                try:
                    same = os.path.samestat(os.stat(bak), os.stat(out))
                except OSError:
                    same = False
                if same:
                    os.unlink(bak)
                else:
                    os.replace(bak, out)
            except OSError as exc:
                print("omavpn: не удалось откатить %s: бэкап %s (%s)"
                      % (base, bak, exc), file=sys.stderr)
        raise
    for bak, _linked in backups.values():
        try:
            os.unlink(bak)
        except OSError as exc:
            print("omavpn: не удалось удалить бэкап %s: %s" % (bak, exc),
                  file=sys.stderr)
finally:
    for _base, tmp in staged:
        if os.path.exists(tmp):
            try:
                os.unlink(tmp)
            except OSError:
                pass
PY
  rm -rf "$TMP"
fi

# Xray уже стоял, но без гео-баз (старый установщик распаковывал только сам
# бинарник). Докачиваем архив, чтобы достать недостающие dat, не трогая
# работающий xray и не переустанавливая его.
if [ -x "$BIN_DIR/xray" ] \
   && { [ ! -f "$BIN_DIR/geosite.dat" ] || [ ! -f "$BIN_DIR/geoip.dat" ]; }; then
  say "Докачиваю гео-базы Xray (geosite.dat/geoip.dat)…"
  TMP="$(mktemp -d)"
  curl -fL --retry 3 -o "$TMP/xray.zip" "$XRAY_URL"
  verify_sha256 "$TMP/xray.zip" "$XRAY_SHA256" "${XRAY_ASSET:-$XRAY_URL}"
  python3 - "$TMP/xray.zip" "$BIN_DIR" <<'PY'
import sys, zipfile, os, shutil, tempfile
zf = zipfile.ZipFile(sys.argv[1])
dest = sys.argv[2]
required = [base for base in ("geosite.dat", "geoip.dat")
            if not os.path.exists(os.path.join(dest, base))]
if not required:
    sys.exit(0)

# Проверяем архив до копирования: нечего докачивать — не пишем ничего.
members = {}
for name in zf.namelist():
    base = os.path.basename(name)
    if base in required and base not in members:
        members[base] = name
missing = [base for base in required if base not in members]
if missing:
    sys.exit("в архиве Xray нет гео-баз: нет " + ", ".join(missing))

# Новых файлов нет — только отсутствующие dat. Публикация идёт rename'ом из
# временного файла в том же каталоге: атомарно, окна «dat нет» не возникает.
# xray не трогаем — он уже установлен и может быть занят ядром (ETXTBSY).
staged = []
try:
    for base in required:
        fd, tmp = tempfile.mkstemp(prefix="." + base + ".stage-", dir=dest)
        try:
            with os.fdopen(fd, "wb") as dst, zf.open(members[base]) as src:
                shutil.copyfileobj(src, dst)
            os.chmod(tmp, 0o644)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise
        staged.append((base, tmp))
    published = []
    try:
        for base, tmp in staged:
            os.replace(tmp, os.path.join(dest, base))
            published.append(base)
    except BaseException:
        # Неполный набор dat хуже прежнего состояния: убираем уже созданные.
        for base in published:
            try:
                os.unlink(os.path.join(dest, base))
            except OSError as exc:
                print("omavpn: не удалось убрать новый %s: %s" % (base, exc),
                      file=sys.stderr)
        raise
finally:
    for _base, tmp in staged:
        if os.path.exists(tmp):
            try:
                os.unlink(tmp)
            except OSError:
                pass
PY
  rm -rf "$TMP"
fi

# --- sing-box ---------------------------------------------------------------
if [ -x "$BIN_DIR/sing-box" ] && [ -z "${FORCE:-}" ]; then
  say "sing-box уже установлен ($(timeout 5 "$BIN_DIR/sing-box" version 2>/dev/null | head -1))"
else
  say "Скачиваю sing-box…"
  TMP="$(mktemp -d)"
  curl -fL --retry 3 -o "$TMP/sb.tar.gz" "$SB_URL"
  verify_sha256 "$TMP/sb.tar.gz" "$SB_SHA256" "${SB_ASSET:-$SB_URL}"
  tar -xzf "$TMP/sb.tar.gz" -C "$TMP"
  found="$(find "$TMP" -type f -name sing-box | head -1)"
  [ -n "$found" ] || { echo "sing-box не найден в архиве"; exit 1; }
  # Публикация атомарна: сначала временный файл рядом с целью, затем mv
  # (rename в одном каталоге). Прямая запись в цель (как было) при обрыве на
  # середине оставляла битый бинарник без отката; теперь обрыв оставляет
  # прежний sing-box, а недописанный staged-файл убирается ниже.
  staged="$(mktemp "$BIN_DIR/.sing-box.stage-XXXXXX")"
  if install -m 0755 "$found" "$staged" && mv -f -- "$staged" "$BIN_DIR/sing-box"; then
    :
  else
    rm -f -- "$staged"
    echo "sing-box: не удалось установить" >&2
    exit 1
  fi
  rm -rf "$TMP"
fi

# --- привилегированная часть -----------------------------------------------
# Все root-операции собраны в ОДИН запрос ниже: root-owned бинарники, setcap,
# два хука и polkit-правило. Это максимум одна аутентификация на установку
# (а при NOPASSWD sudo — ни одной). Отдельный setcap здесь больше не нужен:
# он ставился на пользовательский бинарник, который затем заменяется
# root-owned копией.
say "Дальше один root-запрос: root-owned бинарники, setcap, хуки и polkit."
warn "  setcap cap_net_admin,cap_net_raw+ep на /usr/local/libexec/omavpn/sing-box;"
warn "  /etc/NetworkManager/dispatcher.d/95-omavpn-net + system-sleep/hook;"
warn "  /etc/polkit-1/rules.d/49-omavpn.rules (4 запроса DNS при VPN restart)."
warn "Без root установка продолжится: CLI и виджет встанут, TUN — нет."

# --- CLI --------------------------------------------------------------------
say "Ставлю CLI в $LOCAL_BIN/omavpn"
install -m 0755 "$HERE/bin/omavpn" "$LOCAL_BIN/omavpn"

# --- Общее ядро bypass-manager (issue #2.1) ---------------------------------
# CLI ``omavpn`` делегирует ядру генерацию конфига Xray и разбор ссылок (3E);
# в чистой установке ядра нет — первое подключение падает ModuleNotFoundError.
# Кладём ядро в ~/.local/lib (рядом с omavpn_core): bin/omavpn добавляет этот
# каталог на sys.path (паттерн bin/omavpn-agent: parents[1]/lib). Источник —
# src/ корня монорепо; вне монорепо ядра нет — установка не ломается.
BYPASS_CORE_LIB="$HOME_DIR/.local/lib"
BYPASS_SRC="$HERE/../../src/bypass_manager"
if [ -d "$BYPASS_SRC" ]; then
  say "Ставлю общее ядро bypass-manager в $BYPASS_CORE_LIB…"
  install -d -m 0755 "$BYPASS_CORE_LIB"
  # staging + подмена: копия во временный каталог, затем mv новой версии на
  # место старой (старая — в .old и удаляется); сбой копирования не оставляет
  # полурабочего ядра.
  STAGE_CORE="$BYPASS_CORE_LIB/.bypass_manager.stage.$$"
  rm -rf "$STAGE_CORE"
  cp -R "$BYPASS_SRC" "$STAGE_CORE"
  rm -rf "$BYPASS_CORE_LIB/bypass_manager.old"
  if [ -d "$BYPASS_CORE_LIB/bypass_manager" ]; then
    mv "$BYPASS_CORE_LIB/bypass_manager" "$BYPASS_CORE_LIB/bypass_manager.old"
  fi
  # issue #3, пункт 3: сбой второго mv не должен оставлять штатный путь
  # пустым и убирать резерв — при set -e скрипт вышел бы с пустым
  # bypass_manager и потерянным прежним ядром. Возвращаем .old на место
  # и прерываем установку с внятной ошибкой.
  if ! mv "$STAGE_CORE" "$BYPASS_CORE_LIB/bypass_manager"; then
    rm -rf "$STAGE_CORE"
    if [ -d "$BYPASS_CORE_LIB/bypass_manager.old" ]; then
      mv "$BYPASS_CORE_LIB/bypass_manager.old" "$BYPASS_CORE_LIB/bypass_manager"
    fi
    warn "Не удалось поставить ядро bypass-manager — прежнее ядро возвращено на место."
    exit 1
  fi
  rm -rf "$BYPASS_CORE_LIB/bypass_manager.old"
else
  warn "Ядро bypass-manager не найдено ($BYPASS_SRC) — конфиг Xray не сгенерировать."
fi

# --- zapret-скрипты ---------------------------------------------------------
# omavpn-zapret2-install ищет соседей рядом с собой (бандл — bin/../zapret) или
# в установленной раскладке ~/.local/share/omavpn/zapret. Без этих файлов
# установщик не найдёт ни zapret-env.sh, ни мигратор, и обновление компонента
# «zapret» из панели останется без shell-части.
if [ -f "$HERE/bin/omavpn-zapret2-install" ]; then
  install -m 0755 "$HERE/bin/omavpn-zapret2-install" "$LOCAL_BIN/omavpn-zapret2-install"
fi
if [ -d "$HERE/zapret" ]; then
  say "Ставлю zapret-скрипты в $SHARE/zapret…"
  mkdir -p "$SHARE/zapret"
  for name in zapret2-state.sh zapret2-migrate.sh zapret2-wan.sh \
              zapret-setup.sh zapret2-strategy.sh zapret2-strategy-install.sh \
              zapret-env.sh; do
    if [ -f "$HERE/zapret/$name" ]; then
      write_script "$HERE/zapret/$name" "$SHARE/zapret/$name"
    fi
  done
fi

# --- Пересборка TUN после сети/сна: user-юнит ------------------------------
# Root-хук только стартует этот юнит; вся логика (пробы, restart) выполняется
# от пользователя, без root-процесса и без исполнения пользовательских файлов
# от root.
say "Ставлю user-юнит пересборки TUN (omavpn-net-rebuild)…"
install -m 0755 "$HERE/bin/omavpn-net-rebuild" "$LOCAL_BIN/omavpn-net-rebuild"
install -d -m 0755 "$HOME_DIR/.config/systemd/user"
write_unit "$HOME_DIR/.config/systemd/user/omavpn-net-rebuild.service" \
  <"$HERE/system/omavpn-net-rebuild.service"
if command -v systemctl >/dev/null 2>&1; then
  systemctl --user daemon-reload >/dev/null 2>&1 || true
fi

# --- Runtime v4: агент, клиент и пакет omavpn_core ---------------------------
# Панель v4 (manifest entryPoints.barWidget = PanelV4.qml) говорит с агентом по
# unix-сокету. Без этих файлов виджет остаётся без данных, а fallback-клиент
# omavpnctl ищется в ~/.local/bin. Раскладка совпадает с расчётом путей в
# bin/omavpn-agent и bin/omavpnctl: <prefix>/bin + <prefix>/lib/omavpn_core.
if [ -f "$HERE/bin/omavpn-agent" ] && [ -d "$HERE/lib/omavpn_core" ] \
   && [ -f "$HERE/bin/omavpnctl" ]; then
  say "Ставлю runtime v4: omavpn-agent, omavpnctl и omavpn_core…"
  LIB_ROOT="$HOME_DIR/.local/lib"
  LIB_DIR="$LIB_ROOT/omavpn_core"
  SRC_LIB="$HERE/lib/omavpn_core"
  UNIT_DIR="$HOME_DIR/.config/systemd/user"
  AGENT_UNIT="$UNIT_DIR/omavpn-agent.service"
  install -d -m 0755 "$LIB_ROOT"

  # Предпроверка целей — до staging и единой транзакции. Симлинк/файл вместо
  # каталога и симлинк вместо CLI не трогаем: иначе backup/rollback сам
  # окажется опаснее установки.
  if [ -L "$LIB_DIR" ] || { [ -e "$LIB_DIR" ] && [ ! -d "$LIB_DIR" ]; }; then
    warn "$LIB_DIR — симлинк или не каталог. Runtime не трогаю."
    warn "Уберите симлинк/файл вручную и повторите install.sh."
    exit 1
  fi
  for target in "$LOCAL_BIN/omavpn-agent" "$LOCAL_BIN/omavpnctl"; do
    if [ -L "$target" ] || { [ -e "$target" ] && [ ! -f "$target" ]; }; then
      warn "$target — симлинк или не обычный файл. Runtime не трогаю."
      exit 1
    fi
  done

  # Юнит — часть транзакции только если его ещё нет. Существующий файл
  # пользователя (там может быть --enable-actions и свои Environment=) не
  # перезаписываем и не откатываем: он вне транзакции.
  UNIT_ACTION="install"
  if [ -L "$AGENT_UNIT" ] || { [ -e "$AGENT_UNIT" ] && [ ! -f "$AGENT_UNIT" ]; }; then
    UNIT_ACTION="skip"
    warn "$AGENT_UNIT — симлинк или не обычный файл. Юнит не трогаю."
  elif [ -f "$AGENT_UNIT" ]; then
    UNIT_ACTION="preserve"
  fi

  shopt -s nullglob
  SRC_FILES=("$SRC_LIB"/*.py)
  shopt -u nullglob
  if [ ${#SRC_FILES[@]} -eq 0 ]; then
    warn "В $SRC_LIB нет *.py — runtime не установлен."
    exit 1
  fi

  # --- Единая транзакция: lib + два CLI + новый юнит ----------------------
  # Границы: только эти четыре цели. Более ранние шаги (Xray/sing-box/omavpn/
  # caps) и более поздние (хуки, плагин, таймеры) сюда не входят и при сбое
  # здесь не откатываются.
  STAGE_LIB="$(mktemp -d "$LIB_ROOT/.omavpn-stage.XXXXXX")"
  STAGE_BIN="$(mktemp -d "$LOCAL_BIN/.omavpn-stage.XXXXXX")"
  STAGE_DIRS=("$STAGE_LIB" "$STAGE_BIN")
  tx_cleanup() {
    local dir
    for dir in "${STAGE_DIRS[@]}"; do
      if [ -d "$dir" ]; then
        rm -rf -- "$dir" || true
      fi
    done
  }
  # tx_cleanup убирает staging; agent_restore возвращает остановленный агент.
  # Одиночный handler: второй trap на EXIT затёр бы первый. Bash сохраняет
  # исходный код возврата и после handler'а, поэтому rc установки не меняется.
  trap 'tx_cleanup; agent_restore' EXIT
  if [ "$UNIT_ACTION" = "install" ]; then
    if ! mkdir -p "$UNIT_DIR"; then
      tx_cleanup
      warn "Не удалось создать $UNIT_DIR — ничего не изменено."
      exit 1
    fi
    STAGE_UNIT="$(mktemp -d "$UNIT_DIR/.omavpn-stage.XXXXXX")"
    STAGE_DIRS+=("$STAGE_UNIT")
  fi

  TX_TARGETS=()
  TX_BACKUPS=()
  TX_CHANGED=0
  unique_backup() {
    # Отдельные присваивания: в Bash `local a=... b="$a"` раскрывает $a до
    # объявления, и при set -u это «unbound variable».
    local base candidate n
    base="$1.bak-$(date +%Y%m%d-%H%M%S)"
    candidate="$base"
    n=1
    while [ -e "$candidate" ]; do
      candidate="$base-$n"
      n=$((n + 1))
    done
    printf '%s\n' "$candidate"
  }
  rollback_tx() {
    local ok=0 i target backup
    # Новые цели (раньше файла не было) удаляем; старые возвращаем из backup.
    for ((i=${#TX_TARGETS[@]}-1; i>=0; i--)); do
      target="${TX_TARGETS[i]}"
      if [ -e "$target" ] || [ -L "$target" ]; then
        if ! rm -rf -- "$target"; then
          warn "Не удалось удалить новый файл $target."
          ok=1
        fi
      fi
    done
    for ((i=${#TX_BACKUPS[@]}-1; i>=0; i--)); do
      target="${TX_BACKUPS[i]%%|*}"
      backup="${TX_BACKUPS[i]#*|}"
      if [ ! -e "$backup" ] && [ ! -L "$backup" ]; then
        warn "Backup $backup пропал — $target не восстановить."
        ok=1
        continue
      fi
      if [ -e "$target" ] || [ -L "$target" ]; then
        if ! rm -rf -- "$target"; then
          warn "Не удалось удалить $target перед восстановлением."
          ok=1
        fi
      fi
      if ! mv -- "$backup" "$target"; then
        warn "Не удалось вернуть $target из $backup."
        ok=1
      fi
    done
    return "$ok"
  }
  commit_step() { # $1 — staged источник, $2 — цель
    local src="$1" target="$2" backup=""
    if [ -e "$target" ] || [ -L "$target" ]; then
      backup="$(unique_backup "$target")"
      if ! mv -- "$target" "$backup"; then
        warn "Не удалось отодвинуть $target в backup."
        return 1
      fi
      TX_BACKUPS+=("$target|$backup")
      TX_CHANGED=1
    else
      TX_TARGETS+=("$target")
    fi
    if ! mv -- "$src" "$target"; then
      warn "Не удалось поставить $target."
      return 1
    fi
    TX_CHANGED=1
  }
  tx_fail() {
    local entry backup
    warn "$1"
    if [ "$TX_CHANGED" = 0 ]; then
      # Ни один файл ещё не сдвинут: «откатано» здесь было бы ложью.
      warn "Ничего не изменено: откат не требовался."
      exit 1
    fi
    if rollback_tx; then
      warn "Транзакция откатана: прежние файлы возвращены, новые удалены."
    else
      warn "ОТКАТ НЕПОЛНЫЙ. Сохранившиеся backup-пути:"
      for entry in "${TX_BACKUPS[@]}"; do
        backup="${entry#*|}"
        if [ -e "$backup" ] || [ -L "$backup" ]; then
          warn "  $backup"
        fi
      done
      warn "Восстановите вручную; неудалённые новые файлы перечислены выше."
    fi
    exit 1
  }

  if ! install -m 0644 "${SRC_FILES[@]}" "$STAGE_LIB/"; then
    tx_cleanup
    warn "Не удалось подготовить staging runtime — ничего не изменено."
    exit 1
  fi
  if ! install -m 0755 "$HERE/bin/omavpn-agent" "$STAGE_BIN/omavpn-agent" \
     || ! install -m 0755 "$HERE/bin/omavpnctl" "$STAGE_BIN/omavpnctl"; then
    tx_cleanup
    warn "Не удалось подготовить staging CLI — ничего не изменено."
    exit 1
  fi
  if [ "$UNIT_ACTION" = "install" ]; then
    if ! install -m 0644 "$HERE/system/omavpn-agent.service" \
         "$STAGE_UNIT/omavpn-agent.service"; then
      tx_cleanup
      warn "Не удалось подготовить staging юнита — ничего не изменено."
      exit 1
    fi
  fi
  chmod 0755 "$STAGE_LIB" "$STAGE_BIN"

  commit_step "$STAGE_LIB" "$LIB_DIR" \
    || tx_fail "Замена lib/omavpn_core не удалась."
  commit_step "$STAGE_BIN/omavpn-agent" "$LOCAL_BIN/omavpn-agent" \
    || tx_fail "Установка omavpn-agent не удалась."
  commit_step "$STAGE_BIN/omavpnctl" "$LOCAL_BIN/omavpnctl" \
    || tx_fail "Установка omavpnctl не удалась."
  if [ "$UNIT_ACTION" = "install" ]; then
    commit_step "$STAGE_UNIT/omavpn-agent.service" "$AGENT_UNIT" \
      || tx_fail "Установка omavpn-agent.service не удалась."
    warn "Агент поставлен в безопасном режиме (без --enable-actions)."
    warn "Реальные действия включаются вручную правкой ExecStart юнита."
  elif [ "$UNIT_ACTION" = "preserve" ]; then
    # Не перезаписываем: у работающей установки там может быть
    # --enable-actions, и тихая замена на dry-run выключила бы лечение.
    say "omavpn-agent.service уже есть — оставляю как настроен"
    if grep -q -- '--enable-actions' "$AGENT_UNIT" 2>/dev/null; then
      warn "В существующем юните есть --enable-actions — это ваша настройка,"
      warn "установщик её не меняет и реальные действия по умолчанию не включает."
    fi
  else
    warn "Юнит не установлен: цель занята не обычным файлом."
  fi
  if [ ${#TX_BACKUPS[@]} -gt 0 ]; then
    say "Прежние версии сохранены рядом как *.bak-<ts> (транзакция завершена)."
  fi

  if command -v systemctl >/dev/null 2>&1; then
    systemctl --user daemon-reload >/dev/null 2>&1 || true
    # Ранний гейт остановил агент, если он был активен. Повторная проверка —
    # на случай, если процесс подняли параллельно во время установки.
    if systemctl --user is-active --quiet "$AGENT_UNIT_NAME"; then
      # «Активен» ≠ «готов»: у Type=simple сокет открывается позже, а старый
      # процесс мог остаться без нового кода. Проверяем ответ по RPC.
      if wait_agent_ready 10; then
        warn "Агент стал активен во время установки — status отвечает, не перезапускаю."
      else
        AGENT_FAIL="агент был активен во время установки, но omavpnctl status не ответил за 10 с"
      fi
      warn "Новые файлы на диске; перезапустите вручную в окно обслуживания:"
      warn "  systemctl --user restart $AGENT_UNIT_NAME"
    elif [ "$UNIT_ACTION" = "skip" ] || [ ! -f "$AGENT_UNIT" ]; then
      AGENT_FAIL="юнит $AGENT_UNIT не установлен — агенту неоткуда стартовать"
    elif ! systemctl --user enable --now "$AGENT_UNIT_NAME" >/dev/null 2>&1; then
      AGENT_FAIL="systemctl --user enable --now $AGENT_UNIT_NAME завершился ошибкой"
    elif ! wait_agent_ready 30; then
      # Причина отказа — по факту: не поднялся процесс, нет клиента или не
      # ответил RPC. «Готово» без ответа не бывает. Дедлайн общий: Type=simple
      # становится active раньше готовности сокета, поэтому ждём именно ответ
      # status.get (только чтение), а не флаг active; 30 с — запас на медленный
      # старт, который раньше давал ложный exit 1 на rc.2.
      if ! systemctl --user is-active --quiet "$AGENT_UNIT_NAME"; then
        AGENT_FAIL="агент не стал active за 30 с после запуска"
      elif [ ! -x "$LOCAL_BIN/omavpnctl" ]; then
        AGENT_FAIL="не найден $LOCAL_BIN/omavpnctl — проверить готовность нельзя"
      else
        AGENT_FAIL="агент active, но omavpnctl status не ответил за 30 с (status.get — только чтение)"
      fi
    fi
  else
    AGENT_FAIL="systemctl не найден — агент не запущен"
  fi
  if [ -n "$AGENT_FAIL" ]; then
    warn "Агент панели не готов: $AGENT_FAIL"
    warn "  systemctl --user status $AGENT_UNIT_NAME"
    warn "  journalctl --user -u $AGENT_UNIT_NAME -n 50"
  fi
else
  warn "Runtime v4 не установлен: в проекте нет bin/omavpn-agent, bin/omavpnctl"
  warn "или lib/omavpn_core."
  warn "Возьмите исходники bypass-omarchy (git-репозиторий проекта или"
  warn "официальный релиз) и запустите install.sh из корня. Нужны"
  warn "lib/omavpn_core/*.py, bin/omavpn-agent и bin/omavpnctl."
  exit 1
fi

# --- хук на смену сети и выход из сна ---------------------------------------
# Таймер guard живёт на монотонных часах и на время сна «замирает», а autostart
# срабатывает только при входе в сессию. После сна NetworkManager поднимает
# Wi-Fi позже, чем стартует VPN, и sing-box мог собраться без default route —
# TUN есть, трафика нет. Хук ловит up/dhcp4-change у NetworkManager и фазу post
# у system-sleep. Оба пути системные, поэтому нужен root. Без root-owned
# бинарников и caps TUN не поднимется — установка завершится ошибкой; таймеры
# guard при этом всё равно ставятся, чтобы надзор был даже без TUN.
say "Ставлю системные хуки и polkit-правило (root): NetworkManager, сон, DNS…"
HOOK_NM=/etc/NetworkManager/dispatcher.d/95-omavpn-net
HOOK_SLEEP=/usr/lib/systemd/system-sleep/omavpn-net
SYS_BIN=/usr/local/libexec/omavpn
# Содержимое хуков и polkit-правила фиксируется в пользовательском процессе
# (sed по шаблонам) и передаётся root-команде аргументами. Root не читает
# пользовательские temp-файлы: подмена файла в окне ожидания sudo/pkexec
# больше не даёт ни root-кода, ни подменённой политики.
if [ ! -f "$HERE/system/omavpn-net-sleep" ]; then
  warn "нет system/omavpn-net-sleep — установка без sleep-хука невозможна"
  exit 1
fi
HOOK_CONTENT="$(sed -e "s|@USER@|$(id -un)|g" -e "s|@UID@|$(id -u)|g" "$HERE/system/95-omavpn-net")"
SLEEP_CONTENT="$(cat "$HERE/system/omavpn-net-sleep")"
# Те же четыре запроса аутентификации, что при каждом перезапуске VPN:
# systemd-resolved вызывает resolve1.* на omavpn0. Правило снимает их,
# не давая пользователю прав на другие интерфейсы.
POLKIT_DEST=/etc/polkit-1/rules.d/49-omavpn.rules
POLKIT_CONTENT="$(sed -e "s|{{USER}}|$(id -un)|g" "$HERE/system/49-omavpn.rules")"
HOOK_OK=0
# Код root-side копировщика — фиксированная строка этого файла, а не файл в
# /tmp: root исполняет `python3 -c "$helper_code"`, поэтому подменить код
# после аутентификации нельзя. Источники-бинарники передаются путями, но
# открываются с O_NOFOLLOW; симлинк или не-обычный файл — отказ.
HELPER_CODE="$(cat <<'PY'
import os
import shutil
import stat
import sys
import tempfile


def fail(message):
    """Отказ до установки: код 2 и понятный текст в stderr."""
    sys.stderr.write("root-copy: " + message + "\n")
    raise SystemExit(2)


args = sys.argv[1:]
if not args or len(args) % 4:
    fail("нужны четвёрки KIND VALUE DST MODE")
plan = []
for index in range(0, len(args), 4):
    kind, value, target, mode_text = args[index:index + 4]
    if kind not in ("file", "text"):
        fail("неизвестный тип источника: " + kind)
    try:
        mode = int(mode_text, 8)
    except ValueError:
        fail("неверный режим: " + mode_text)
    if not target:
        fail("пустая цель")
    if kind == "file":
        try:
            info = os.lstat(value)
        except OSError as exc:
            fail("нет источника " + value + ": " + str(exc))
        if stat.S_ISLNK(info.st_mode):
            fail("источник — симлинк: " + value)
        if not stat.S_ISREG(info.st_mode):
            fail("источник не обычный файл: " + value)
    plan.append((kind, value, target, mode))

staged = []
committed = []
temporary_files = []
backup_files = []
kept_backups = []


def cleanup(paths):
    for path in paths:
        try:
            os.unlink(path)
        except OSError:
            pass


try:
    # Фаза 1: все данные — в temp-файлы рядом с целями. Ни одна цель ещё не
    # тронута, поэтому сбой здесь не меняет установку.
    for kind, value, target, mode in plan:
        directory = os.path.dirname(target) or "."
        os.makedirs(directory, mode=0o755, exist_ok=True)
        fd, temporary = tempfile.mkstemp(
            prefix="." + os.path.basename(target) + ".", dir=directory)
        try:
            with os.fdopen(fd, "wb") as out:
                if kind == "file":
                    handle = os.open(value, os.O_RDONLY | os.O_NOFOLLOW)
                    with os.fdopen(handle, "rb") as stream:
                        while True:
                            chunk = stream.read(1024 * 1024)
                            if not chunk:
                                break
                            out.write(chunk)
                else:
                    data = value if value.endswith("\n") else value + "\n"
                    out.write(data.encode("utf-8"))
                out.flush()
                os.fsync(out.fileno())
            os.chmod(temporary, mode)
        except BaseException:
            cleanup([temporary])
            raise
        staged.append((temporary, target))
        temporary_files.append(temporary)

    # Фаза 2: бэкап существующей цели → подмена. Сбой на любой цели
    # откатывает все уже подменённые (в обратном порядке).
    for index, (temporary, target) in enumerate(staged):
        backup = ""
        if os.path.lexists(target):
            if os.path.isdir(target) and not os.path.islink(target):
                raise OSError("цель — каталог: " + target)
            backup = os.path.join(
                os.path.dirname(target) or ".",
                "." + os.path.basename(target) + ".bak-"
                + str(os.getpid()) + "-" + str(index))
            if os.path.islink(target):
                os.symlink(os.readlink(target), backup)
            else:
                shutil.copy2(target, backup)
            backup_files.append(backup)
        os.replace(temporary, target)
        committed.append((target, backup))

except BaseException:
    for target, backup in reversed(committed):
        try:
            if backup:
                os.replace(backup, target)
            else:
                os.unlink(target)
        except OSError as exc:
            sys.stderr.write(
                "root-copy: не удалось откатить " + target + ": " + str(exc) + "\n")
            # Бэкап неудавшегося отката не удаляем: иначе восстановить вручную
            # будет нечем. Путь печатаем в finally ниже.
            if backup and os.path.lexists(backup):
                kept_backups.append(backup)
    raise
finally:
    cleanup(temporary_files)
    cleanup([path for path in backup_files if path not in kept_backups])
    for path in kept_backups:
        sys.stderr.write("root-copy: бэкап сохранён: " + path + "\n")
PY
)"
# Граница доверия: до sudo/pkexec родитель фиксирует в argv и код хелпера, и
# содержимое хуков; root ничего не читает из пользовательских файлов, кроме
# бинарников/гео-баз по путям (O_NOFOLLOW). Подмена файлов после
# аутентификации не даёт root-кода.
HOOK_CMD=(sh -c '
set -e
sys_bin=$1
local_bin=$2
bin_dir=$3
hook_content=$4
sleep_content=$5
polkit_content=$6
hook_nm=$7
hook_sleep=$8
polkit_dest=$9
helper_code=${10}
# Один вызов хелпера на все записи: сначала staging всех temp-файлов, затем
# commit с бэкапами. Симлинк или не-обычный источник отменяет всю root-часть,
# сбой на середине — откатывает уже подменённые цели.
set -- file "$local_bin/omavpn" "$sys_bin/omavpn" 0755 \
  file "$bin_dir/sing-box" "$sys_bin/sing-box" 0755 \
  text "$hook_content" "$hook_nm" 0755 \
  text "$sleep_content" "$hook_sleep" 0755 \
  text "$polkit_content" "$polkit_dest" 0644
# Root-owned остаются CLI и sing-box (caps). Гео-базы копируем в системный
# каталог: их может использовать явный XRAY_LOCATION_ASSET, и они не мешают
# пользовательскому комплекту. Файла может не быть (старая установка).
if [ -e "$bin_dir/geosite.dat" ] || [ -L "$bin_dir/geosite.dat" ]; then
  set -- "$@" file "$bin_dir/geosite.dat" "$sys_bin/geosite.dat" 0644
fi
if [ -e "$bin_dir/geoip.dat" ] || [ -L "$bin_dir/geoip.dat" ]; then
  set -- "$@" file "$bin_dir/geoip.dat" "$sys_bin/geoip.dat" 0644
fi
python3 -c "$helper_code" "$@"
setcap cap_net_admin,cap_net_raw+ep "$sys_bin/sing-box"
setcap -r "$bin_dir/sing-box" 2>/dev/null || true
systemctl try-restart polkit >/dev/null 2>&1 || true
# Последним шагом: legacy root-копия xray удаляется, только когда root-часть
# уже выполнена и пользовательский комплект полный. Любой сбой выше (set -e)
# оставляет fallback на месте. Удаляется ТОЛЬКО точный "$sys_bin/xray": путь
# приходит аргументом, env не читается, рекурсии нет.
missing_user=""
[ -x "$bin_dir/xray" ] || missing_user="$missing_user xray"
[ -f "$bin_dir/geosite.dat" ] || missing_user="$missing_user geosite.dat"
[ -f "$bin_dir/geoip.dat" ] || missing_user="$missing_user geoip.dat"
if [ -z "$missing_user" ]; then
  rm -f "$sys_bin/xray"
else
  printf "[!] пользовательский комплект Xray неполный (нет:%s) — legacy %s/xray оставлен\n" \
    "$missing_user" "$sys_bin" >&2
fi
' sh "$SYS_BIN" "$LOCAL_BIN" "$BIN_DIR" "$HOOK_CONTENT" "$SLEEP_CONTENT" \
  "$POLKIT_CONTENT" "$HOOK_NM" "$HOOK_SLEEP" "$POLKIT_DEST" "$HELPER_CODE")
if sudo -n "${HOOK_CMD[@]}" 2>/dev/null; then
  HOOK_OK=1
elif [ -t 0 ] && [ -t 1 ] && sudo "${HOOK_CMD[@]}"; then
  HOOK_OK=1
elif command -v pkexec >/dev/null 2>&1 &&
     timeout 120 pkexec "${HOOK_CMD[@]}"; then
  HOOK_OK=1
fi
if [ "$HOOK_OK" = 1 ]; then
  say "хук и polkit-правило стоят: $HOOK_NM, $HOOK_SLEEP, $POLKIT_DEST"
  if command -v getcap >/dev/null 2>&1; then
    if getcap "$SYS_BIN/sing-box" 2>/dev/null | grep -q 'cap_net_admin'; then
      say "caps: $(getcap "$SYS_BIN/sing-box")"
    else
      warn "setcap не сработал на $SYS_BIN/sing-box — TUN не поднимется."
      warn "  sudo setcap cap_net_admin,cap_net_raw+ep $SYS_BIN/sing-box"
    fi
  fi
else
  ROOT_FAIL=1
  warn "Не удалось выполнить root-часть (нет root)."
  warn "Без неё не будет root-owned бинарников, caps, хуков и polkit-правила."
  warn "Туннель будет восстанавливаться по таймеру guard, а не сразу после сна."
  warn "Поставить вручную:"
  warn "  sed -e 's|@USER@|$(id -un)|g' -e 's|@UID@|$(id -u)|g' system/95-omavpn-net | sudo tee $HOOK_NM >/dev/null && sudo chmod 0755 $HOOK_NM"
  warn "  sudo install -o root -g root -m 0755 system/omavpn-net-sleep $HOOK_SLEEP"
  warn "  sed 's|{{USER}}|$(id -un)|g' system/49-omavpn.rules | sudo tee $POLKIT_DEST >/dev/null && sudo chmod 0644 $POLKIT_DEST"
  warn "Caps: sudo setcap cap_net_admin,cap_net_raw+ep $SYS_BIN/sing-box"
fi

# Root-копия ядра больше не ставится: bin/omavpn запускает пользовательский
# xray, а legacy-файл "$SYS_BIN/xray" удаляет root-часть выше (если
# пользовательский комплект на месте). Сверять тут нечего.

# --- Плагин панели -----------------------------------------------------------
if ! install_panel_plugin; then
  warn "Плагин панели не готов: $PANEL_FAIL"
fi

# Готовность разделена: VPN-таймеры (guard, route-audit, refilter, updates)
# работают через CLI и не зависят от панели/агентского сокета. Их отсутствие
# оставило бы VPN без надзора, если панель не встала (например, rescan в TTY
# без живой оболочки). Автозапуск и всё, что требует агента, — отдельный гейт.
RUNTIME_OK=1     # сюда дошли только после успешной раскладки runtime v4
readiness() {    # $1 — AGENT_FAIL, $2 — PANEL_FAIL
  AGENT_OK=1
  if [ -n "$1" ]; then AGENT_OK=0; fi
  PANEL_OK=1
  if [ -n "$2" ]; then PANEL_OK=0; fi
  TIMERS_OK=$RUNTIME_OK
  AUTOSTART_ENABLED=0
}
readiness "$AGENT_FAIL" "$PANEL_FAIL"
vpn_timers_ready() { [ "$TIMERS_OK" = 1 ]; }
# Автозапуск поднимает VPN при входе: без root-owned бинарников и caps он
# запускал бы заведомо нерабочий туннель. Панель может быть включена и без root.
autostart_ready() { [ "$AGENT_OK" = 1 ] && [ "$PANEL_OK" = 1 ] && [ -z "$ROOT_FAIL" ]; }
install_result_code() { [ "$AGENT_OK" = 1 ] && [ "$PANEL_OK" = 1 ] && [ -z "$ROOT_FAIL" ]; }

# --- CLI виджета «Обходы» --------------------------------------------------
if [ -f "$HERE/bin/bypass-status" ]; then
  install -m 0755 "$HERE/bin/bypass-status" "$LOCAL_BIN/bypass-status"
fi

# --- Проверка и установка обновлений --------------------------------------
# Виджет умеет скачать его сам, но установка должна ставить всё сразу: иначе
# раздел «Обновления» до первого запуска панели остаётся пустым.
if [ -f "$HERE/bin/omavpn-updater" ]; then
  install -m 0755 "$HERE/bin/omavpn-updater" "$LOCAL_BIN/omavpn-updater"
fi

# --- Надзиратель за обходами (omavpn-guard) --------------------------------
# Проверяет YouTube/Discord/Telegram и лечит: поднимает VPN, чинит профиль,
# перезапускает tg-ws-proxy, перебирает ноды, просит zapret-autotune
# перепроверить стратегии. VPN никогда не выключает.
if [ -f "$HERE/bin/omavpn-guard" ]; then
  say "Ставлю надзиратель omavpn-guard и его таймеры…"
  install -m 0755 "$HERE/bin/omavpn-guard" "$LOCAL_BIN/omavpn-guard"
  mkdir -p "$HOME_DIR/.config/systemd/user"

  write_unit "$HOME_DIR/.config/systemd/user/omavpn-guard.service" <<'EOF'
[Unit]
Description=Проверка и самовосстановление VPN/YouTube/Discord/Telegram (omavpn-guard)

[Service]
Type=oneshot
ExecStart=%h/.local/bin/omavpn-guard
# 4200 с: худший законный прогон — autotune-перебор (1200 с), перебор нод
# (до 750 с), heal (420 с) и несколько подъёмов VPN. При 3600 с systemd убивал
# guard посреди лечения, и в лог не попадало состояние (бэкофф/итог). Внутри
# скрипта свой дедлайн 3900 с: он заканчивает работу сам, с записью в лог.
TimeoutStartSec=4200
# 150 с на остановку: по SIGTERM guard восстанавливает исходную ноду (до 90 с на
# `omavpn node` + ожидание туннеля), и systemd не должен добивать его раньше.
TimeoutStopSec=150
SuccessExitStatus=1
Nice=10
# KillMode=process обязателен: аудит/guard перезапускают VPN, а xray и sing-box
# живут в cgroup юнита (omavpn запускает их через setsid, но из cgroup не выводит).
# Без этого systemd по завершении oneshot-юнита убивает их вместе с собой, и VPN
# ложится после каждого исправленного маршрута, а guard — после каждой проверки.
KillMode=process
EOF

  write_unit "$HOME_DIR/.config/systemd/user/omavpn-guard.timer" <<'EOF'
[Unit]
Description=Периодическая проверка обходов

[Timer]
OnBootSec=120s
# OnActiveSec не даёт таймеру выстрелить сразу при установке: OnBootSec
# отсчитывается от загрузки, а она могла быть много часов назад.
OnActiveSec=120s
OnUnitInactiveSec=10min
AccuracySec=30s
# Разброс, чтобы guard и аудит маршрутов не стартовали в одну секунду и не
# перезапускали туннель одновременно (аудит — RandomizedDelaySec=180).
RandomizedDelaySec=60
Unit=omavpn-guard.service

[Install]
WantedBy=timers.target
EOF

  write_unit "$HOME_DIR/.config/systemd/user/omavpn-autostart.service" <<'EOF'
[Unit]
Description=Поднять VPN при входе, если он был включён (omavpn)
After=graphical-session.target
PartOf=graphical-session.target

[Service]
Type=oneshot
ExecStart=%h/.local/bin/omavpn-guard --autostart
RemainAfterExit=yes
# Таймаут больше ожидания лока в --autostart (AUTOSTART_LOCK_WAIT=1260 с):
# иначе systemd убивал юнит раньше, чем guard дожидался идущего прогона, и VPN
# после входа не поднимался. 1500 с — ожидание лока плюс запас на подъём VPN.
TimeoutStartSec=1500
# KillMode=process, как у guard/аудита: omavpn поднимает xray и sing-box из
# cgroup этого юнита, и без process они умерли бы вместе с oneshot-запуском,
# то есть VPN ложился бы сразу после автозапуска.
KillMode=process

[Install]
WantedBy=graphical-session.target
EOF

  systemctl --user daemon-reload >/dev/null 2>&1 || true
  if vpn_timers_ready; then
    systemctl --user enable --now omavpn-guard.timer >/dev/null 2>&1 || \
      warn "Не удалось включить omavpn-guard.timer — включи вручную: systemctl --user enable --now omavpn-guard.timer"
  else
    warn "Runtime не готов — omavpn-guard.timer НЕ включён."
  fi
  # Автозапуск требует готового агента и панели: без них он поднимал бы VPN
  # для неработающей панели.
  if autostart_ready; then
    if systemctl --user enable omavpn-autostart.service >/dev/null 2>&1; then
      AUTOSTART_ENABLED=1
    else
      warn "Не удалось включить omavpn-autostart.service — включи вручную: systemctl --user enable omavpn-autostart.service"
    fi
  else
    warn "Агент/панель не готовы — omavpn-autostart.service НЕ включён."
  fi
fi

# --- Аудит маршрутов --------------------------------------------------------
# Каждые 10 минут проверяет домены из ROUTE_PROBES: если домен по текущему
# маршруту не отвечает, а через VPN отвечает — ставит оверрайд
# (omavpn route set ... proxy) и перезапускает sing-box. Раз в сутки —
# перепроверка старых оверрайдов: снять и посмотреть, не работает ли direct.
if [ -x "$LOCAL_BIN/bypass-status" ] && [ -x "$LOCAL_BIN/omavpn" ]; then
  if command -v systemctl >/dev/null 2>&1; then
    say "Ставлю таймеры аудита маршрутов (route-audit)…"
    mkdir -p "$HOME_DIR/.config/systemd/user"

    write_unit "$HOME_DIR/.config/systemd/user/omavpn-route-audit.service" <<EOF
[Unit]
Description=Router audit: a domain that fails on its current route moves to a working one
After=network-online.target

[Service]
Type=oneshot
# %h, а не подставленный абсолютный путь: если в домашнем каталоге есть
# пробел, ExecStart без кавычек systemd разбирает по словам и юнит не
# запускается вовсе.
ExecStart=%h/.local/bin/bypass-status --route-audit
Nice=10
# 1200 с, а не 600: прогон двусторонний (7 проб × 2 попытки × 10 с) и может
# сделать до четырёх перезапусков VPN. С 600 с systemd убивал юнит между
# переключением и откатом — домен оставался на непроверенном пути.
TimeoutStartSec=1200
# KillMode=process обязателен: аудит/guard перезапускают VPN, а xray и sing-box
# живут в cgroup юнита (omavpn запускает их через setsid, но из cgroup не выводит).
# Без этого systemd по завершении oneshot-юнита убивает их вместе с собой, и VPN
# ложится после каждого исправленного маршрута, а guard — после каждой проверки.
KillMode=process
EOF

    write_unit "$HOME_DIR/.config/systemd/user/omavpn-route-audit.timer" <<'EOF'
[Unit]
Description=Periodic route audit (direct/proxy per domain)

[Timer]
OnBootSec=3min
# OnActiveSec — от запуска самого таймера: без него на только что включённом
# таймере OnBootSec уже в прошлом, а OnUnitActiveSec ссылается на последний
# запуск сервиса, которого не было, и таймер висит в active (elapsed) с Trigger: n/a.
OnActiveSec=3min
OnUnitActiveSec=10min
# 180 с, а не 30: с 30 с аудит регулярно попадал в тот же момент, что и guard
# (у него RandomizedDelaySec=60), и оба перезапускали VPN почти одновременно.
RandomizedDelaySec=180
Persistent=true
Unit=omavpn-route-audit.service

[Install]
WantedBy=timers.target
EOF

    write_unit "$HOME_DIR/.config/systemd/user/omavpn-route-recheck.service" <<EOF
[Unit]
Description=Route overrides recheck: try direct again for old proxy overrides
After=network-online.target

[Service]
Type=oneshot
ExecStart=%h/.local/bin/bypass-status --route-audit-recheck
Nice=10
# 1200 с: снятие пачки оверрайдов, перезапуск, проба каждого домена (2 попытки
# по 10 с) и ещё один перезапуск на возврат. 900 с не хватало на 10+ доменов.
TimeoutStartSec=1200
# KillMode=process обязателен: аудит/guard перезапускают VPN, а xray и sing-box
# живут в cgroup юнита (omavpn запускает их через setsid, но из cgroup не выводит).
# Без этого systemd по завершении oneshot-юнита убивает их вместе с собой, и VPN
# ложится после каждого исправленного маршрута, а guard — после каждой проверки.
KillMode=process
EOF

    write_unit "$HOME_DIR/.config/systemd/user/omavpn-route-recheck.timer" <<'EOF'
[Unit]
Description=Daily route override recheck

[Timer]
OnBootSec=12min
# OnActiveSec — от запуска таймера, иначе на свежевключённом таймере NEXT пуст
OnActiveSec=12min
OnUnitActiveSec=24h
RandomizedDelaySec=5min
Persistent=true
Unit=omavpn-route-recheck.service

[Install]
WantedBy=timers.target
EOF

    systemctl --user daemon-reload >/dev/null 2>&1 || true
    if vpn_timers_ready; then
      systemctl --user enable --now omavpn-route-audit.timer >/dev/null 2>&1 || \
        warn "Не удалось включить omavpn-route-audit.timer — включи вручную: systemctl --user enable --now omavpn-route-audit.timer"
      systemctl --user enable --now omavpn-route-recheck.timer >/dev/null 2>&1 || \
        warn "Не удалось включить omavpn-route-recheck.timer — включи вручную: systemctl --user enable --now omavpn-route-recheck.timer"
      # Однократный запуск без блокировки: OnUnitActiveSec отсчитывается от
      # последнего запуска сервиса, и первый прогон должен случиться сразу, а не
      # ждать OnActiveSec/OnBootSec.
      systemctl --user start --no-block omavpn-route-audit.service >/dev/null 2>&1 || true
      systemctl --user start --no-block omavpn-route-recheck.service >/dev/null 2>&1 || true
    else
      warn "Runtime не готов — таймеры аудита маршрутов НЕ включены."
    fi
  else
    warn "systemctl не найден — таймеры аудита маршрутов не поставлены (bypass-status --route-audit можно запускать вручную)"
  fi
fi

# --- Ежедневная проверка обновлений ----------------------------------------
if [ -x "$LOCAL_BIN/bypass-status" ]; then
  say "Ставлю таймер проверки обновлений (zapret, tg-ws-proxy)…"
  mkdir -p "$HOME_DIR/.config/systemd/user"
  write_unit "$HOME_DIR/.config/systemd/user/omavpn-updates.service" <<EOF
[Unit]
Description=Check component updates (zapret, tg-ws-proxy)

[Service]
Type=oneshot
ExecStart=%h/.local/bin/bypass-status --updates
EOF
  write_unit "$HOME_DIR/.config/systemd/user/omavpn-updates.timer" <<'EOF'
[Unit]
Description=Daily component update check

[Timer]
OnBootSec=5min
OnActiveSec=5min
OnUnitActiveSec=24h
Persistent=true

[Install]
WantedBy=timers.target
EOF
  systemctl --user daemon-reload >/dev/null 2>&1 || true
  if vpn_timers_ready; then
    systemctl --user enable --now omavpn-updates.timer >/dev/null 2>&1 || \
      warn "Не удалось включить omavpn-updates.timer — включи вручную: systemctl --user enable --now omavpn-updates.timer"
  else
    warn "Runtime не готов — omavpn-updates.timer и omavpn-autoupdate.timer НЕ включены."
  fi

  # --- Проверка обновлений по таймеру (без установки кода) -----------------
  # Раньше этот таймер сам применял обновления виджета и компонентов и
  # перезапускал оболочку — без подтверждения и всегда из изменяемой ветки
  # main. Теперь `--auto-json` — только проверка: обновляет кэш, который
  # показывает панель. Код меняется лишь по явной команде человека
  # (`--update-json` из панели/CLI). Уже установленные таймеры со старой
  # строкой ExecStart после обновления updater'а ведут себя так же — проверка.
  write_unit "$HOME_DIR/.config/systemd/user/omavpn-autoupdate.service" <<'EOF'
[Unit]
Description=omavpn update check (does not install)

[Service]
Type=oneshot
ExecStart=%h/.local/bin/omavpn-updater --auto-json
Nice=10
TimeoutStartSec=600
EOF
  write_unit "$HOME_DIR/.config/systemd/user/omavpn-autoupdate.timer" <<'EOF'
[Unit]
Description=Daily omavpn update check

[Timer]
OnBootSec=10min
OnActiveSec=10min
OnUnitInactiveSec=24h
RandomizedDelaySec=900
Persistent=true

[Install]
WantedBy=timers.target
EOF
  systemctl --user daemon-reload >/dev/null 2>&1 || true
  if vpn_timers_ready; then
    systemctl --user enable --now omavpn-autoupdate.timer >/dev/null 2>&1 || \
      warn "Не удалось включить omavpn-autoupdate.timer — включи вручную: systemctl --user enable --now omavpn-autoupdate.timer"
  fi
fi

# --- Re:filter: списки заблокированного в РФ -------------------------------
# Готовые бинарные rule-set'ы (домены + IP) обновляются раз в сутки. Отдельный
# юнит, а не общий updates: наборы весят ~0,6 МБ, и их обновление при изменении
# перезапускает туннель — это должно быть видно в журнале отдельной строкой.
mkdir -p "$HOME_DIR/.config/systemd/user"
write_unit "$HOME_DIR/.config/systemd/user/omavpn-refilter.service" <<EOF
[Unit]
Description=Re:filter: обновление списков заблокированных в РФ доменов и IP
After=network-online.target

[Service]
Type=oneshot
ExecStart=%h/.local/bin/omavpn refilter update
Nice=10
# 400 с: два файла по 120 с на скачивание + до 60 с на разбор sing-box каждый,
# плюс перезапуск туннеля при изменении списка. Меньший таймаут убивал законное
# обновление на плохой сети.
TimeoutStartSec=400
# KillMode=process: при изменении списка omavpn перезапускает VPN, а xray и
# sing-box живут в cgroup юнита — иначе systemd убил бы их вместе с собой.
KillMode=process
EOF

write_unit "$HOME_DIR/.config/systemd/user/omavpn-refilter.timer" <<'EOF'
[Unit]
Description=Daily Re:filter list update

[Timer]
OnBootSec=10min
OnActiveSec=10min
OnUnitActiveSec=24h
RandomizedDelaySec=2min
Persistent=true
Unit=omavpn-refilter.service

[Install]
WantedBy=timers.target
EOF

systemctl --user daemon-reload >/dev/null 2>&1 || true
if vpn_timers_ready; then
  systemctl --user enable --now omavpn-refilter.timer >/dev/null 2>&1 || \
    warn "Не удалось включить omavpn-refilter.timer — включи вручную: systemctl --user enable --now omavpn-refilter.timer"
else
  warn "Runtime не готов — omavpn-refilter.timer НЕ включён."
fi

# --- Подписка ---------------------------------------------------------------
SUB_FILE="$HOME_DIR/.config/omavpn/subscription"
if [ ! -s "$SUB_FILE" ]; then
  if [ -n "${OMAVPN_SUB_URL:-}" ]; then
    printf '%s\n' "$OMAVPN_SUB_URL" > "$SUB_FILE"
    chmod 600 "$SUB_FILE"
    say "URL подписки сохранён в $SUB_FILE"
  else
    warn "URL подписки не задан. Положи его в $SUB_FILE (chmod 600) или задай OMAVPN_SUB_URL и перезапусти установку."
  fi
fi

say "Загружаю подписку…"
"$LOCAL_BIN/omavpn" --json update || warn "Не удалось загрузить подписку (проверьте сеть)"

# Списки Re:filter — сразу, без ручных действий: иначе «Заблокированные в РФ —
# через VPN» первые сутки работало бы без самих списков. Сбой сети установку не
# рвёт: таймер подтянет наборы позже.
say "Загружаю списки Re:filter (заблокированные в РФ домены и IP)…"
"$LOCAL_BIN/omavpn" --json refilter update \
  || warn "Списки Re:filter не загрузились — обновятся по таймеру omavpn-refilter.timer (systemctl --user start omavpn-refilter.service)"

# --- tg-ws-proxy: системный юнит должен смотреть на настоящий бинарь ----------
# В tg-ws-proxy 1.11.4 появился системный юнит tg-ws-proxy.service с
# ExecStart=/usr/bin/tg-ws-proxy, а там остаётся старый python-обёртыш. Без
# drop-in автозапуск поднимает не тот бинарь, а guard видит «юнит мёртв» и
# лечит Telegram по кругу.
if command -v systemctl >/dev/null 2>&1 \
   && systemctl --user cat tg-ws-proxy.service >/dev/null 2>&1; then
  TG_UNIT_DIR="$HOME_DIR/.config/systemd/user/tg-ws-proxy.service.d"
  # Свой drop-in пишется с префиксом zz: systemd применяет drop-in в
  # лексикографическом порядке, и наш обязан идти ПОСЛЕ пользовательского
  # override.conf — иначе его ExecStart перекрыл бы наши аргументы.
  TG_DROPIN="$TG_UNIT_DIR/zz-omavpn-exec.conf"
  # Файл, который писали прежние версии установщика. Удаляем его только при
  # точном совпадении с нашим шаблоном: иначе это чужая настройка.
  TG_LEGACY="$TG_UNIT_DIR/override.conf"
  # Drop-in из PR с именем 10-…: сортировался раньше пользовательского
  # override.conf и мог перекрыть его аргументы. Только удаляем, не правим.
  TG_STALE="$TG_UNIT_DIR/10-omavpn-exec.conf"
  TG_BIN="$HOME_DIR/.local/bin/tg-ws-proxy"

  # Хвост аргументов первого подходящего ExecStart= из файла $1. Годится
  # только известный путь: иначе не угадываем и возвращаем 1. Пустой
  # ExecStart= (сброс команды) пропускается, CRLF в аргументы не попадает.
  # Продолжения строки («\» в конце) склеиваются через пробел, как у systemd:
  # иначе в drop-in попал бы хвостовой «\» и следующая строка приклеилась бы
  # к ExecStart. Комментарии и пустые строки между продолжениями
  # игнорируются (man systemd.syntax). Содержимое файла наружу не печатаем:
  # там может быть --secret.
  tgws_args_from_file() {
    local raw logical=""
    [ -f "$1" ] || return 1
    while IFS= read -r raw || [ -n "$raw" ]; do
      raw="${raw%$'\r'}"
      case "$raw" in
        '' | '#'* | ';'*) continue ;;
      esac
      if [ "${raw%\\}" != "$raw" ]; then
        logical+="${raw%\\} "
        continue
      fi
      logical+="$raw"
      case "$logical" in
        'ExecStart=/usr/bin/tg-ws-proxy'|'ExecStart=%h/.local/bin/tg-ws-proxy')
          printf '\n'
          return 0
          ;;
        'ExecStart=/usr/bin/tg-ws-proxy '*|'ExecStart=%h/.local/bin/tg-ws-proxy '*)
          printf '%s\n' "${logical#*tg-ws-proxy }"
          return 0
          ;;
      esac
      logical=""
    done <"$1"
    return 1
  }

  remove_legacy_override() {
    [ -f "$TG_LEGACY" ] || return 0
    local legacy_ok=0
    if [ "$(grep -c '^ExecStart=' "$TG_LEGACY" 2>/dev/null || true)" = 1 ] \
       && grep -qxE '^\[Service\]$' "$TG_LEGACY" \
       && grep -qxE '^ExecStart=%h/\.local/bin/tg-ws-proxy$' "$TG_LEGACY" \
       && [ "$(grep -cvE '^\[Service\]$|^ExecStart=%h/\.local/bin/tg-ws-proxy$|^$' "$TG_LEGACY")" = 0 ]; then
      legacy_ok=1
    fi
    if [ "$legacy_ok" = 1 ]; then
      local bak
      bak="$TG_LEGACY.omavpn.bak-$(date +%Y%m%d-%H%M%S)"
      # Без бэкапа оригинал не удаляем: шаблон опознан, но история важнее.
      if ! cp -p "$TG_LEGACY" "$bak" 2>/dev/null; then
        warn "tg-ws-proxy: бэкап $TG_LEGACY не создан — оставляю оригинал"
        return 1
      fi
      rm -f "$TG_LEGACY"
      rmdir "$TG_UNIT_DIR" 2>/dev/null || true
      return 0
    fi
    warn "tg-ws-proxy: $TG_LEGACY содержит чужие настройки — оставляю его как есть"
    return 1
  }

  if [ ! -x "$TG_BIN" ]; then
    # Установщик не ставит бинарь tg-ws-proxy. Безусловный drop-in на
    # несуществующий путь ломает следующий запуск старого /usr/bin/tg-ws-proxy.
    # Убираем только собственные файлы проекта.
    if [ -f "$TG_DROPIN" ] || [ -f "$TG_STALE" ]; then
      # Своё: свежий zz-… и старый 10-… из PR. Чужие drop-in не трогаем.
      rm -f "$TG_DROPIN" "$TG_STALE"
      warn "tg-ws-proxy: нет $TG_BIN — собственный drop-in удалён"
    fi
    remove_legacy_override || true
    systemctl --user daemon-reload >/dev/null 2>&1 \
      || warn "tg-ws-proxy: daemon-reload не выполнен"
    rmdir "$TG_UNIT_DIR" 2>/dev/null || true
  else
    # Старый override.conf, если он целиком наш, убираем ДО нового drop-in:
    # иначе два ExecStart всплывут на проверке systemd-analyze.
    remove_legacy_override || true
    # Аргументы (--port, --secret, --no-secure) не теряем и не выдумываем.
    # Главнее override.conf пользователя: он применяется последним, и его
    # ExecStart перекрывает базовый юнит. Незнакомый путь — не угадываем,
    # предупреждаем и берём аргументы базового юнита. Меняется только путь.
    TG_ARGS=""
    TG_ARGS_OK=0
    if [ -f "$TG_LEGACY" ]; then
      TG_ARGS="$(tgws_args_from_file "$TG_LEGACY")" && TG_ARGS_OK=1 || TG_ARGS=""
      if [ "$TG_ARGS_OK" = 0 ] && grep -q '^ExecStart=' "$TG_LEGACY" 2>/dev/null; then
        warn "tg-ws-proxy: в $TG_LEGACY ExecStart с незнакомым путём — аргументы беру из базового юнита"
      fi
    fi
    if [ "$TG_ARGS_OK" = 0 ]; then
      TG_BASE_EXEC="$(systemctl --user cat tg-ws-proxy.service 2>/dev/null \
        | grep -m1 '^ExecStart=' || true)"
      TG_CMD="${TG_BASE_EXEC#ExecStart=}"
      case "$TG_CMD" in
        *" "*) TG_ARGS="${TG_CMD#* }" ;;
        *) TG_ARGS="" ;;
      esac
    fi
    mkdir -p "$TG_UNIT_DIR"
    # В аргументах бывает --secret из пользовательского override.conf
    # (файл 0600). Drop-in не должен даже на миг стать читаемым всем.
    (
      umask 077
      {
        printf '[Service]\n'
        # Пустой ExecStart= сбрасывает команду базовой службы. Без него
        # Type=simple получает две команды и юнит отказывается загружаться
        # («Service has more than one ExecStart= setting … Refusing»).
        printf 'ExecStart=\n'
        if [ -n "$TG_ARGS" ]; then
          printf 'ExecStart=%%h/.local/bin/tg-ws-proxy %s\n' "$TG_ARGS"
        else
          printf 'ExecStart=%%h/.local/bin/tg-ws-proxy\n'
        fi
      } >"$TG_DROPIN"
    )
    if ! systemctl --user daemon-reload; then
      rm -f "$TG_DROPIN"
      warn "tg-ws-proxy: daemon-reload не выполнен — drop-in отменён"
      systemctl --user daemon-reload >/dev/null 2>&1 || true
    else
      # Проверяем, что юнит действительно разбирается, а не просто «файл есть».
      if ! command -v systemd-analyze >/dev/null 2>&1; then
        say "tg-ws-proxy: drop-in на $TG_BIN установлен (systemd-analyze недоступен)"
      elif systemd-analyze --user verify tg-ws-proxy.service >/dev/null 2>&1; then
        say "tg-ws-proxy: drop-in на $TG_BIN проверен systemd-analyze"
      else
        rm -f "$TG_DROPIN"
        systemctl --user daemon-reload >/dev/null 2>&1 || true
        warn "tg-ws-proxy: systemd-analyze отверг drop-in — оставлен прежний ExecStart"
      fi
      systemctl --user enable tg-ws-proxy.service >/dev/null 2>&1 \
        || warn "tg-ws-proxy: не удалось включить автозапуск юнита"
    fi
    # Прокси мог остаться запущенным вне systemd после обновления компонента:
    # переводим его под юнит, чтобы автозапуск и проверки работали.
    if pgrep -x tg-ws-proxy >/dev/null 2>&1 \
       && ! systemctl --user is-active --quiet tg-ws-proxy.service; then
      say "Перевожу tg-ws-proxy под systemd (иначе не будет автозапуска)…"
      systemctl --user restart tg-ws-proxy.service >/dev/null 2>&1 \
        || warn "tg-ws-proxy: не удалось перезапустить юнит"
    fi
  fi
fi

# --- zapret2: пакет и миграция с zapret1 ------------------------------------
# Вызов стоит в самом конце: runtime и CLI уже разложены, root-часть отработала.
# Без --no-zapret2 установщик сам поставит zapret2-bin (только готовые бинарники)
# и мигрирует zapret1. Результат — отдельная строка ZAPRET2_NOTE: неудача
# zapret2 не делает установку неуспешной, RUNTIME_OK и итоговый код от неё не
# зависят (пакетный менеджер и мигратор отвечают только за zapret2).
ZAPRET2_NOTE=""
ZAPRET2_INSTALLER="${OMAVPN_ZAPRET2_INSTALL:-$HERE/bin/omavpn-zapret2-install}"
install_zapret2() {
  local out="" rc=0
  if [ "$PLUGIN_ONLY" = 1 ]; then
    ZAPRET2_NOTE="zapret2: пропущен — режим --plugin-only"
    return 0
  fi
  if [ "$SKIP_ZAPRET2" = 1 ]; then
    ZAPRET2_NOTE="zapret2: пропущен — --no-zapret2"
    return 0
  fi
  if [ ! -f "$ZAPRET2_INSTALLER" ]; then
    ZAPRET2_NOTE="zapret2: пропущен — нет $ZAPRET2_INSTALLER"
    return 0
  fi
  out="$(bash "$ZAPRET2_INSTALLER" --quiet 2>/dev/null)" || rc=$?
  if [ -n "$out" ]; then
    ZAPRET2_NOTE="$(printf '%s\n' "$out" | tail -n1)"
  else
    ZAPRET2_NOTE="zapret2: не установлен (код $rc)"
  fi
  return 0
}
install_zapret2

# --- Версии установленного ---------------------------------------------------
# Снимок того, что реально лежит на диске: агент читает его в
# updater.installed_versions и без файла показывает компоненты как «неизвестно».
# Best-effort: любой сбой записи (нет python3, нечитаемый бинарь) не меняет код
# установки — файл просто не появится.
write_versions_file() {
  python3 - "$HOME_DIR/.local/state/omavpn/versions.json" \
    "$HERE/lib/omavpn_core/__init__.py" "$BIN_DIR" "$HOME_DIR" <<'PY' || true
import json, os, re, subprocess, sys

target, init_py, bin_dir, home = sys.argv[1:5]


def module_version(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as handle:
            text = handle.read()
    except OSError:
        return ""
    match = re.search(r'^__version__\s*=\s*["\']([^"\']+)["\']', text, re.MULTILINE)
    return match.group(1).strip() if match else ""


def first_line(argv):
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return ""
    lines = (done.stdout or done.stderr or "").strip().splitlines()
    return lines[0].strip() if lines else ""


def package_version():
    try:
        done = subprocess.run(["pacman", "-Q", "zapret2-bin"], capture_output=True,
                              text=True, timeout=10)
    except (OSError, subprocess.SubprocessError):
        return ""
    parts = (done.stdout or "").split() if done.returncode == 0 else []
    return parts[1] if len(parts) > 1 else ""


def version_number(text):
    """Только число версии из вывода ядра.

    xray печатает «Xray 26.3.27 (…», sing-box — «sing-box version 1.14.1»;
    в снимке должно лежать «26.3.27»/«1.14.1», иначе updater видит строку
    без версии в начале. Если числа нет — пишем строку как есть.
    """
    match = re.search(r"\d+(?:\.\d+)+", text or "")
    return match.group(0) if match else (text or "").strip()


def tgws_version():
    try:
        with open(os.path.join(home, ".local", "share", "tgwsproxy", "version"),
                  encoding="utf-8") as handle:
            return handle.readline().strip()
    except OSError:
        return ""


versions = {
    "program": module_version(init_py),
    "xray-core": version_number(first_line([os.path.join(bin_dir, "xray"), "version"])),
    "sing-box": version_number(first_line([os.path.join(bin_dir, "sing-box"), "version"])),
    "tgws": tgws_version(),
    "zapret": package_version(),
}
directory = os.path.dirname(target)
os.makedirs(directory, exist_ok=True)
tmp = target + ".tmp"
with open(tmp, "w", encoding="utf-8") as handle:
    json.dump(versions, handle, ensure_ascii=False, indent=2)
    handle.write("\n")
os.replace(tmp, target)
PY
}
write_versions_file

# --- Итог -------------------------------------------------------------------
# «Готово» без работающего агента — ровно та ошибка, из-за которой панель на
# чистой установке оставалась без данных. Отсутствие root-части тоже провал:
# без root-owned sing-box и caps TUN не поднимется, VPN работать не будет.
if ! install_result_code; then
  echo >&2
  echo "Установка НЕ завершена полностью." >&2

  if [ -n "$ROOT_FAIL" ]; then
    cat >&2 <<EOF

Root-часть НЕ выполнена: нет root-owned бинарников в /usr/local/libexec/omavpn,
нет caps на системном sing-box, нет хуков NetworkManager/sleep и polkit-правила.
Без caps TUN-туннель не поднимется — VPN работать не будет.

Повторить установку (root-пароль установщик спросит сам):
  cd $HERE && ./install.sh
Запуск через sudo запрещён: пользовательская часть уедет в /root.
Если sudo недоступен, тот же ./install.sh из терминала сам попробует pkexec.
EOF
  fi

  cat >&2 <<EOF

Агент:  ${AGENT_FAIL:-готов}
Панель: ${PANEL_FAIL:-готова}

VPN-таймеры (guard, route-audit, refilter, updates) включены: $TIMERS_OK (1 — да).
Автозапуск агента: $AUTOSTART_ENABLED (1 — включён).

$ZAPRET2_NOTE

Проверить: systemctl --user status $AGENT_UNIT_NAME
           journalctl --user -u $AGENT_UNIT_NAME -n 50

Затем:     systemctl --user start $AGENT_UNIT_NAME
           omarchy plugin enable $PLUGIN_ID
           omarchy bar move $PLUGIN_ID --section right
EOF
  if [ "$AUTOSTART_ENABLED" != 1 ] && autostart_ready; then
    echo "           systemctl --user enable omavpn-autostart.service" >&2
  fi
  exit 1
fi

cat <<EOF

Готово.

  $ZAPRET2_NOTE

  Подключить:      omavpn on
  Отключить:       omavpn off
  Статус:          omavpn status
  Список:          omavpn profiles
  Проверить IP:    omavpn check
  Re:filter:       omavpn refilter status | on | off | update
  Подписка:        omavpn subscription get | set <url>
  Полный сброс:    omavpn reset

Виджет $PLUGIN_ID должен появиться в правой части панели Omarchy.
Если его нет: omarchy plugin enable $PLUGIN_ID && omarchy bar move $PLUGIN_ID --section right
EOF

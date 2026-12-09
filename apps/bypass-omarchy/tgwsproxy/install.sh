#!/usr/bin/env bash
# Установка tg-ws-proxy (локальный MTProto-прокси для Telegram Desktop) без root.
# Скачивает бинарь из релиза либо — если официальной сборки под эту архитектуру
# нет — собирает консольный прокси из исходников в venv. Ставит иконку,
# .desktop и автозапуск.
set -euo pipefail

REPO="Flowseal/tg-ws-proxy"
# Пин версии и хеша — из манифеста bypass-manager (шаг C, D-019);
# переопределение окружения приоритетнее. Архитектура без официальной
# сборки — MAN_TGWS_ASSET пуст (установка из исходников, как раньше);
# нет манифеста или TODO-хеши — отказ (§5.2.1).
MAN_TGWS_VER=""; MAN_TGWS_SHA256=""; MAN_TGWS_ASSET=""
if command -v python3 >/dev/null 2>&1; then
  _tgw_dir="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
  _tgw_pins="$(python3 "$_tgw_dir/../bin/manifest-read.py" 2>&1)" \
    && _tgw_rc=0 || _tgw_rc=$?
  if [ "$_tgw_rc" -eq 0 ]; then
    eval "$_tgw_pins"
  elif [ "$_tgw_rc" -ne 2 ]; then
    echo "$_tgw_pins" >&2
    exit "$_tgw_rc"
  fi
fi
VERSION="${TGWSPROXY_VERSION:-${MAN_TGWS_VER:-1.10.4}}"
ICON_URL="https://raw.githubusercontent.com/${REPO}/v${VERSION}/icon.ico"
ICON_SHA256="${TGWSPROXY_ICON_SHA256:-4b3108858a414b35d0a6fde2e304fb7ae18e5b2831e69e9e492cfdb1b048009d}"

HOME_DIR="${HOME:?}"
BIN="$HOME_DIR/.local/bin/tg-ws-proxy"
ICON_DIR="$HOME_DIR/.local/share/icons/hicolor/64x64/apps"
APP_DIR="$HOME_DIR/.local/share/applications"
AUTOSTART="$HOME_DIR/.config/autostart"
CONF="$HOME_DIR/.config/TgWsProxy/config.json"
SRC_DIR="$HOME_DIR/.local/share/tgwsproxy/src"
VENV_DIR="$HOME_DIR/.local/share/tgwsproxy/venv"

# Официальные бинарники tg-ws-proxy собираются только под amd64; на aarch64
# (Asahi) и других архитектурах бинарь релиза не запустится. Там ставим
# консольный прокси из исходников: виджету нужен слушающий порт и имя процесса.
ARCH="$(uname -m 2>/dev/null || echo unknown)"
case "$ARCH" in
  x86_64|amd64)
    ASSET="${MAN_TGWS_ASSET:-TgWsProxy_linux_amd64}"
    URL="https://github.com/${REPO}/releases/download/v${VERSION}/${ASSET}"
    SHA256="${TGWSPROXY_SHA256:-${MAN_TGWS_SHA256:-818ce6c3c49b0e07f1ab689586adf3a23ec5106fd4f947848f7d8145f8ba2676}}"
    ;;
  *)
    ASSET=""
    URL=""
    SHA256=""
    ;;
esac

say() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[!]\033[0m %s\n' "$*"; }

verify_sha256() { # $1 — файл, $2 — ожидаемый sha256, $3 — имя
  if [ -z "$2" ]; then
    echo "Нет sha256 для $3. Задай TGWSPROXY_SHA256/TGWSPROXY_ICON_SHA256 и повтори."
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

install_release() {
  say "Скачиваю tg-ws-proxy ($URL)"
  local tmp
  tmp="$(mktemp)"
  curl -fL --retry 3 -o "$tmp" "$URL"
  verify_sha256 "$tmp" "$SHA256" "$ASSET"
  install -Dm755 "$tmp" "$BIN"
  rm -f "$tmp"
}

install_source() { # $1 — версия (тег без v)
  local ver="$1" tool
  say "Официальной сборки под $ARCH нет — собираю из исходников v$ver (pip, без root)"
  for tool in git python3; do
    command -v "$tool" >/dev/null || { echo "Нужен '$tool' в PATH"; exit 1; }
  done
  rm -rf "$SRC_DIR" "$VENV_DIR"
  mkdir -p "$SRC_DIR"
  say "Исходники"
  git clone --depth 1 --branch "v$ver" "https://github.com/${REPO}.git" "$SRC_DIR" >/dev/null
  say "Python-окружение и зависимости (PyPI)"
  # venv на Debian без python3-venv падает сырым «ensurepip is not available»:
  # без перевода пользователь не понимает, что доустанавливать.
  if ! python3 -m venv "$VENV_DIR"; then
    echo "ОШИБКА: не удалось создать venv в $VENV_DIR." >&2
    echo "  Поставь python3-venv (Debian/Ubuntu) или python-virtualenv и повтори:" >&2
    echo "  bash tgwsproxy/install.sh" >&2
    exit 1
  fi
  "$VENV_DIR/bin/pip" install --upgrade pip >/dev/null 2>&1 || true
  # --no-deps: из зависимостей апстрима консольному пути (proxy.tg_ws_proxy:main)
  # нужны только certifi (обязательно) и cryptography (опционально: в
  # proxy/_aes.py есть fallback на ctypes/libcrypto). Pillow, psutil,
  # customtkinter и pystray нужны трею, а колёс под armv7l у них нет —
  # установка падала на их сборке.
  "$VENV_DIR/bin/pip" install --quiet --no-deps "$SRC_DIR"
  if ! "$VENV_DIR/bin/pip" install --quiet certifi; then
    echo "ОШИБКА: не удалось поставить certifi из PyPI (нужен для TLS-проверок)." >&2
    echo "  Проверь доступ к PyPI и повтори: bash tgwsproxy/install.sh" >&2
    exit 1
  fi
  if ! "$VENV_DIR/bin/pip" install --quiet cryptography; then
    warn "cryptography не поставилась — прокси пойдёт через системный libcrypto;"
    warn "  если и его нет, поставь openssl: пакет libssl (Debian-подобные)"
  fi
  # Консольная сборка не создаёт конфиг сама: виджет берёт из него secret/port.
  mkdir -p "$(dirname "$CONF")"
  if [ ! -f "$CONF" ]; then
    python3 - "$CONF" <<'PY'
import json, os, sys
path = sys.argv[1]
with open(path, "w", encoding="utf-8") as handle:
    json.dump({"port": 1443, "host": "127.0.0.1",
               "secret": os.urandom(16).hex(),
               "cfproxy": True, "h2": True, "pool_size": 4},
              handle, indent=2)
    handle.write("\n")
PY
    chmod 600 "$CONF"
  fi
  # Имя установленного файла — tg-ws-proxy: по нему работают pgrep в виджете
  # и автозапуск. Обёртка читает актуальные secret/host/port/pool/cfproxy из
  # config.json.
  cat > "$BIN" <<'EOS'
#!/bin/sh
# Сгенерировано tgwsproxy/install.sh: сборка из исходников (официальной
# сборки под эту архитектуру нет). Параметры берём из config.json.
case "${1:-}" in
  --version) cat "$HOME/.local/share/tgwsproxy/version" 2>/dev/null; exit 0 ;;
esac
CONF="$HOME/.config/TgWsProxy/config.json"
VENV="$HOME/.local/share/tgwsproxy/venv"
secret="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("secret",""))' "$CONF" 2>/dev/null || true)"
host="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("host","127.0.0.1"))' "$CONF" 2>/dev/null || true)"
port="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("port",1443))' "$CONF" 2>/dev/null || true)"
pool="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("pool_size",4))' "$CONF" 2>/dev/null || true)"
cfproxy="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("cfproxy",True))' "$CONF" 2>/dev/null || true)"
# --no-cfproxy: в конфиге cfproxy=false значит «не прикрываться Cloudflare».
cf_flag=""
[ "${cfproxy:-True}" = "False" ] && cf_flag="--no-cfproxy"
# secret остаётся в argv: upstream принимает его только флагом; слушатель на
# 127.0.0.1, поэтому значение не видно другим машинам.
exec "$VENV/bin/tg-ws-proxy" --host "${host:-127.0.0.1}" --port "${port:-1443}" \
  --pool-size "${pool:-4}" ${secret:+--secret "$secret"} $cf_flag \
  --log-file "$HOME/.config/TgWsProxy/proxy.log"
EOS
  chmod 0755 "$BIN"
}

for tool in curl sha256sum; do
  command -v "$tool" >/dev/null || { echo "Нужен '$tool' в PATH"; exit 1; }
done

mkdir -p "$HOME_DIR/.local/bin" "$ICON_DIR" "$APP_DIR" "$AUTOSTART"

# Фактически установленная версия важнее запланированной загрузки: если бинарь
# уже есть, а FORCE не задан, писать в метаданные $VERSION нельзя — панель
# покажет версию, которой на диске нет.
FRESH_INSTALL=0
if [ -x "$BIN" ] && [ -z "${FORCE:-}" ]; then
  # Не запускаем "$BIN --version": PyInstaller-сборка может проигнорировать
  # аргумент и стартовать прокси вместо печати версии — установщик зависал.
  _ver="$(cat "$HOME_DIR/.local/share/tgwsproxy/version" 2>/dev/null || true)"
  say "tg-ws-proxy уже установлен: ${_ver:-$BIN}"
elif [ -n "$ASSET" ]; then
  install_release
  FRESH_INSTALL=1
else
  install_source "$VERSION"
  FRESH_INSTALL=1
fi
mkdir -p "$HOME_DIR/.local/share/tgwsproxy"
if [ "$FRESH_INSTALL" = 1 ]; then
  printf '%s\n' "$VERSION" > "$HOME_DIR/.local/share/tgwsproxy/version"
else
  # Уже установленный бинарь мог быть другой версии: записываем её, только
  # если она читается. Иначе оставляем прежнюю запись — подменять её версией
  # «запланированной загрузки» нельзя.
  DETECTED="$(timeout 5 "$BIN" --version 2>/dev/null \
    | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)"
  if [ -n "$DETECTED" ]; then
    printf '%s\n' "$DETECTED" > "$HOME_DIR/.local/share/tgwsproxy/version"
  elif [ ! -s "$HOME_DIR/.local/share/tgwsproxy/version" ]; then
    warn "версия установленного tg-ws-proxy неизвестна — запись о версии не создаю"
  fi
fi

say "Иконка"
if command -v magick >/dev/null || command -v convert >/dev/null; then
  mkdir -p "$ICON_DIR"
  TMPICO="$(mktemp --suffix=.ico)"
  if curl -fsSL -o "$TMPICO" "$ICON_URL"; then
    verify_sha256 "$TMPICO" "$ICON_SHA256" "icon.ico"
    (magick "$TMPICO[5]" -background none -alpha on "$ICON_DIR/tg-ws-proxy.png" 2>/dev/null \
      || convert "$TMPICO[5]" -background none -alpha on "$ICON_DIR/tg-ws-proxy.png") || warn "не удалось сконвертировать иконку"
  fi
  rm -f "$TMPICO"
else
  warn "нет imagemagick (magick/convert) — иконка пропущена"
fi

say "Ярлык и автозапуск"
write_desktop() {
  cat > "$1" <<EOF
[Desktop Entry]
Type=Application
Name=tg-ws-proxy
Comment=Local MTProto proxy server for partial bypassing of Telegram loading
Exec=$BIN
Icon=tg-ws-proxy
Terminal=false
Categories=Network;Utility;
$( [ "$2" = autostart ] && echo 'X-GNOME-Autostart-enabled=true' )
EOF
}
write_desktop "$APP_DIR/tg-ws-proxy.desktop" app
write_desktop "$AUTOSTART/tg-ws-proxy.desktop" autostart

command -v update-desktop-database >/dev/null && update-desktop-database "$APP_DIR" >/dev/null 2>&1 || true

# Порт из конфигурации, а не из константы: пользователь мог поменять его,
# а сообщение о готовности обязано называть реальный адрес.
read_conf() { # $1 — ключ, $2 — значение по умолчанию
  if command -v python3 >/dev/null && [ -f "$CONF" ]; then
    python3 - "$CONF" "$1" "$2" <<'PY' 2>/dev/null || printf '%s\n' "$2"
import json, sys
try:
    value = json.load(open(sys.argv[1], encoding="utf-8")).get(sys.argv[2])
except (OSError, ValueError, AttributeError):
    value = None
print(sys.argv[3] if value in (None, "") else value)
PY
  else
    printf '%s\n' "$2"
  fi
}

port_ready() { # $1 — хост, $2 — порт; 0, если кто-то принимает соединение
  (exec 3<>"/dev/tcp/$1/$2") 2>/dev/null
}

PORT="$(read_conf port 1443)"
HOST="$(read_conf host 127.0.0.1)"

say "Запуск"
if pgrep -x tg-ws-proxy >/dev/null 2>&1; then
  say "уже запущен"
else
  setsid -f "$BIN" >/dev/null 2>&1 || {
    echo "ОШИБКА: не удалось запустить $BIN" >&2
    exit 1
  }
fi

# Готовность проверяется делом: nc/ss показывают порт, а не жизнь процесса.
ready=0
i=0
while [ "$i" -lt 20 ]; do
  if port_ready "$HOST" "$PORT"; then ready=1; break; fi
  sleep 0.5
  i=$((i + 1))
done
if [ "$ready" != 1 ]; then
  echo "ОШИБКА: tg-ws-proxy не слушает $HOST:$PORT за 10 с" >&2
  echo "  проверь: systemctl --user status tg-ws-proxy (или ps -x | grep tg-ws-proxy)" >&2
  exit 1
fi

# Конфиг мог появиться при первом запуске: перечитываем адрес перед ссылкой.
PORT="$(read_conf port "$PORT")"
HOST="$(read_conf host "$HOST")"
if command -v python3 >/dev/null && [ -f "$CONF" ]; then
  SECRET="$(read_conf secret "")"
  if [ -n "$SECRET" ]; then
    say "Ссылка для Telegram (открой в Telegram):"
    echo "    tg://proxy?server=127.0.0.1&port=${PORT}&secret=dd${SECRET}"
  fi
fi

if [ -n "$ASSET" ]; then
  tray_hint='иконка в трее -> «Открыть в Telegram», либо'
else
  tray_hint='трея в сборке из исходников нет — открой ссылку выше или панель «Обходы» → Telegram, либо'
fi

cat <<EOF

Готово. tg-ws-proxy слушает ${HOST}:${PORT}.
Подключи Telegram Desktop: $tray_hint
вручную (MTProto, ${HOST}:${PORT}, secret из $CONF).
EOF

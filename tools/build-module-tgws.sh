#!/usr/bin/env bash
# tools/build-module-tgws.sh — сборка пакета tg-ws-proxy (Linux, P5.1).
#
# Стратегия: автономная сборка (PyInstaller onefile). Vendored-зависимости
# httpx[http2]/certifi/h2/cryptography превышают предел состава пакета v1
# (256 файлов), поэтому — штатная автономная сборка в один исполняемый файл.
#
# Вход: снапшот Flowseal/tg-ws-proxy (закреплённый SHA, UPSTREAM.json),
# Python 3.11+, git. Выход: каталог пакета (manifest.json + файл).
#
# Использование: bash tools/build-module-tgws.sh [версия] [каталог]
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${1:-1.0.0}"
OUT="${2:-dist/module-tgws}"

# 1. Сверка снапшота upstream (закреплённый SHA + дайджесты файлов).
REPO="$(mktemp -d)/tgws-upstream"
PIN_SHA="$(python3 -c "import json;print(json.load(open('tools/module-tgws/UPSTREAM.json'))['sha'])")"
git clone "$(python3 -c "import json;print(json.load(open('tools/module-tgws/UPSTREAM.json'))['repo'])")" "$REPO"
git -C "$REPO" checkout "$PIN_SHA"
[ "$(git -C "$REPO" rev-parse HEAD)" = "$PIN_SHA" ] || { echo "SHA снапшота не совпадает"; exit 1; }
python3 - <<'PY'
import json, hashlib, sys, os
pin = json.load(open('tools/module-tgws/UPSTREAM.json'))
repo = os.environ['REPO']
for path, want in pin['files'].items():
    got = hashlib.sha256(open(os.path.join(repo, path), 'rb').read()).hexdigest()
    if got != want:
        sys.exit(f"дайджест {path} не совпадает")
print("снапшот upstream сверен")
PY
export REPO

# 2. Автономная сборка: venv + закреплённые зависимости + PyInstaller onefile.
BUILD="$(mktemp -d)/tgws-build"
mkdir -p "$BUILD"
cp -r "$REPO/proxy" "$BUILD/proxy"
cp tools/module-tgws/run_proxy.py "$BUILD/run_proxy.py"
python3 -m venv "$BUILD/venv"
"$BUILD/venv/bin/python" -m pip install -q 'httpx[http2]==0.28.1' certifi h2 'cryptography==46.0.5' pyinstaller
"$BUILD/venv/bin/python" -m PyInstaller --onefile --console --name tg-ws-proxy \
    --paths "$BUILD/proxy" \
    --hidden-import httpx --hidden-import h2 --hidden-import certifi \
    "$BUILD/run_proxy.py"

# 3. Каталог пакета: исполняемый файл + лицензия upstream (MIT).
PKG="$(mktemp -d)/tgws-pkg"
mkdir -p "$PKG/bin"
cp "$BUILD/dist/tg-ws-proxy" "$PKG/bin/tg-ws-proxy"
cp "$REPO/LICENSE" "$PKG/LICENSE"

# 4. Манифест v1 (digest/размер, пределы состава) — общий упаковщик.
go run ./cmd/pack-module -dir "$PKG" -id tg-ws-proxy -version "$VERSION" \
    -kind service -entry bin/tg-ws-proxy -os linux -arch amd64 \
    -provides tg-ws-proxy.local -out "$OUT"
echo "пакет: $OUT"
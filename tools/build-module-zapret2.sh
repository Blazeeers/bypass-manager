#!/usr/bin/env bash
# tools/build-module-zapret2.sh — сборка пакета zapret2 (Linux, P5.1/P3).
#
# Источник: bol-van/zapret2, закреплённый SHA b2be05b (сборка из исходников,
# бинарники upstream — только в releases, не коммитим сторонние бинарники).
# Точка входа: nfqws2 (nfq2/nfqws.c). Ресурсы: lua/*.lua (входят в состав
# пакета; каталог доверенных профилей profiles.json — с digest ресурсов).
#
# Требуется тулчейн: make gcc zlib libcap libnetfilter-queue libmnl luajit
# (см. .qwen снапшот docs/compile/build_howto_unix.txt). Отсутствие — явный
# отказ, не ложный успех.
#
# Использование: bash tools/build-module-zapret2.sh [версия] [каталог]
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${1:-1.0.0}"
OUT="${2:-dist/module-zapret2}"
PIN_SHA="b2be05b5b98474181af719c6b1bffb2fabe987ae"

REPO="$(mktemp -d)/zapret2"
git clone https://github.com/bol-van/zapret2 "$REPO"
git -C "$REPO" checkout "$PIN_SHA"
[ "$(git -C "$REPO" rev-parse HEAD)" = "$PIN_SHA" ] || { echo "SHA zapret2 не совпадает"; exit 1; }

# Сборка nfqws2 из исходников (тулчейн должен быть установлен).
make -C "$REPO" nfqws2 || { echo "сборка nfqws2 не удалась (проверьте тулчейн)"; exit 1; }
NFQWS="$(find "$REPO" -name nfqws2 -type f | head -1)"
[ -n "$NFQWS" ] || { echo "nfqws2 не найден после сборки"; exit 1; }

# Каталог пакета: бинарник + lua-ресурсы + profiles.json (доверенный каталог).
PKG="$(mktemp -d)/zapret2-pkg"
mkdir -p "$PKG/bin" "$PKG/lua"
cp "$NFQWS" "$PKG/bin/nfqws2"
cp "$REPO"/lua/*.lua "$PKG/lua/"

# profiles.json: каталог доверенных профилей (digest ресурсов считается здесь).
python3 - "$PKG" <<'PY'
import json, hashlib, sys, os
pkg = sys.argv[1]
profiles = []
for name in sorted(os.listdir(os.path.join(pkg, 'lua'))):
    path = 'lua/' + name
    digest = hashlib.sha256(open(os.path.join(pkg, path), 'rb').read()).hexdigest()
    profiles.append({
        "id": name[:-4], "version": "1.0.0", "engine_gen": 2, "os": "linux",
        "min_version": "2.0.0", "max_version": "2.9.9",
        "resources": [path], "checksums": {path: digest},
        "args": ["--dpi-desync=auto"], "description": name,
    })
json.dump({"schema": 1, "profiles": profiles}, open(os.path.join(pkg, 'profiles.json'), 'w'), indent=1)
PY

# Манифест v1 (digest/размер, пределы состава) — общий упаковщик.
go run ./cmd/pack-module -dir "$PKG" -id zapret2 -version "$VERSION" \
    -kind service -entry bin/nfqws2 -os linux -arch amd64 \
    -provides zapret2.dpi -out "$OUT"
echo "пакет: $OUT"
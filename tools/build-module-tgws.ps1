# tools/build-module-tgws.ps1 — сборка пакета tg-ws-proxy (Windows, P5.1).
#
# Стратегия: автономная сборка (PyInstaller onefile). Vendored-зависимости
# httpx[http2]/certifi/h2/cryptography — это ~300 файлов, что превышает предел
# состава пакета v1 (256 файлов); поэтому используется штатная автономная
# сборка в один исполняемый файл, а не обход проверки вложенным архивом.
#
# Вход: снапшот Flowseal/tg-ws-proxy (закреплённый SHA, см. UPSTREAM.json),
# Python 3.11+ для сборки. Выход: каталог пакета (manifest.json + файл).
#
# Использование: pwsh -File tools/build-module-tgws.ps1 [-Version <v>] [-Out <каталог>]
[CmdletBinding()]
param(
    [string]$Version = "1.0.0",
    [string]$Out = "dist/module-tgws"
)
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

# 1. Сверка снапшота upstream (закреплённый SHA + дайджесты файлов).
$pin = Get-Content 'tools/module-tgws/UPSTREAM.json' | ConvertFrom-Json
$repo = Join-Path $env:TEMP 'tgws-upstream'
if (-not (Test-Path (Join-Path $repo '.git'))) {
    git clone $pin.repo $repo
}
git -C $repo fetch origin
git -C $repo checkout $pin.sha
$actual = git -C $repo rev-parse HEAD
if ($actual -ne $pin.sha) { throw ("SHA снапшота " + $actual + " != закреплённому " + $pin.sha) }
foreach ($prop in $pin.files.PSObject.Properties) {
    $hash = (Get-FileHash (Join-Path $repo ($prop.Name -replace '/', '\')) -Algorithm SHA256).Hash.ToLower()
    if ($hash -ne $prop.Value) { throw ("дайджест " + $prop.Name + " не совпадает") }
}
Write-Host 'снапшот upstream сверен'

# 2. Автономная сборка: venv + закреплённые зависимости + PyInstaller onefile.
$build = Join-Path $env:TEMP 'tgws-build'
if (Test-Path $build) { Remove-Item $build -Recurse -Force }
New-Item -ItemType Directory -Path $build -Force | Out-Null
Copy-Item (Join-Path $repo 'proxy') (Join-Path $build 'proxy') -Recurse
Copy-Item 'tools/module-tgws/run_proxy.py' (Join-Path $build 'run_proxy.py')
python -m venv (Join-Path $build 'venv')
$py = Join-Path $build 'venv/Scripts/python.exe'
& $py -m pip install --disable-pip-version-check -q 'httpx[http2]==0.28.1' 'certifi' 'h2' 'cryptography==46.0.5' 'pyinstaller'
if ($LASTEXITCODE -ne 0) { throw 'установка зависимостей сборки не удалась' }
& $py -m PyInstaller --onefile --console --name tg-ws-proxy `
    --paths (Join-Path $build 'proxy') `
    --hidden-import httpx --hidden-import h2 --hidden-import certifi `
    (Join-Path $build 'run_proxy.py')
if ($LASTEXITCODE -ne 0) { throw 'сборка PyInstaller не удалась' }
$exe = Join-Path $build 'dist/tg-ws-proxy.exe'

# 3. Каталог пакета: исполняемый файл + лицензия upstream (MIT).
$pkg = Join-Path $env:TEMP 'tgws-pkg'
if (Test-Path $pkg) { Remove-Item $pkg -Recurse -Force }
New-Item -ItemType Directory -Path (Join-Path $pkg 'bin') -Force | Out-Null
Copy-Item $exe (Join-Path $pkg 'bin/tg-ws-proxy.exe')
Copy-Item (Join-Path $repo 'LICENSE') (Join-Path $pkg 'LICENSE')

# 4. Манифест v1 (digest/размер, пределы состава) — общий упаковщик.
go run ./cmd/pack-module -dir $pkg -id 'tg-ws-proxy' -version $Version `
    -kind service -entry 'bin/tg-ws-proxy.exe' -os windows -arch amd64 `
    -provides 'tg-ws-proxy.local' -out $Out
if ($LASTEXITCODE -ne 0) { throw 'pack-module не собрал пакет' }
Write-Host ('пакет: ' + (Resolve-Path $Out))
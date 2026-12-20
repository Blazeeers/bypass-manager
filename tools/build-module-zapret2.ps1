# tools/build-module-zapret2.ps1 — сборка пакета zapret2 (Windows, P5.1/P3).
#
# Источник: bol-van/zapret2, закреплённый SHA b2be05b. Точка входа: winws2
# (nfq2, сборка через Cygwin + LuaJIT; см. снапшот docs/compile/
# build_howto_windows.txt). Сторонние бинарники не коммитим — сборка из
# исходников на закреплённом SHA.
#
# Требуется тулчейн Cygwin (make gcc-core zlib-devel) + собранный LuaJIT.
# Отсутствие тулчейна — явный отказ, не ложный успех. Драйвер WinDivert
# НЕ устанавливается автоматически (только проверка наличия при запуске).
#
# Использование: pwsh -File tools/build-module-zapret2.ps1 [-Version <v>] [-Out <каталог>]
[CmdletBinding()]
param(
    [string]$Version = "1.0.0",
    [string]$Out = "dist/module-zapret2"
)
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')
$PinSha = 'b2be05b5b98474181af719c6b1bffb2fabe987ae'

$Repo = Join-Path $env:TEMP 'zapret2-upstream'
if (-not (Test-Path (Join-Path $Repo '.git'))) {
    git clone https://github.com/bol-van/zapret2 $Repo
}
git -C $Repo fetch origin
git -C $Repo checkout $PinSha
if ((git -C $Repo rev-parse HEAD) -ne $PinSha) { throw "SHA zapret2 не совпадает" }

# Сборка winws2 через Cygwin (тулчейн должен быть установлен заранее).
$cygwin = 'C:\cygwin64\bin\bash.exe'
if (-not (Test-Path $cygwin)) {
    throw "Cygwin не найден ($cygwin): установите тулчейн make gcc-core zlib-devel + LuaJIT (docs/compile/build_howto_windows.txt)"
}
& $cygwin -lc "cd /cygdrive/$(($Repo -replace '\\','/' -replace '^C:','/c'))/nfq2 && make winws2"
if ($LASTEXITCODE -ne 0) { throw "сборка winws2 не удалась (проверьте тулчейн)" }
$winws = Get-ChildItem $Repo -Recurse -Filter winws2.exe -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $winws) { throw "winws2.exe не найден после сборки" }

# Каталог пакета: бинарник + lua-ресурсы + profiles.json (доверенный каталог).
$Pkg = Join-Path $env:TEMP 'zapret2-pkg'
if (Test-Path $Pkg) { Remove-Item $Pkg -Recurse -Force }
New-Item -ItemType Directory -Path (Join-Path $Pkg 'bin'), (Join-Path $Pkg 'lua') -Force | Out-Null
Copy-Item $winws.FullName (Join-Path $Pkg 'bin/winws2.exe')
Copy-Item (Join-Path $Repo 'lua/*.lua') (Join-Path $Pkg 'lua')

# profiles.json: каталог доверенных профилей (digest ресурсов считается здесь).
$luaDir = Join-Path $Pkg 'lua'
$profiles = @()
Get-ChildItem $luaDir -Filter *.lua | ForEach-Object {
    $digest = (Get-FileHash $_.FullName -Algorithm SHA256).Hash.ToLower()
    $name = $_.BaseName
    $profiles += @{
        id = $name; version = '1.0.0'; engine_gen = 2; os = 'windows'
        min_version = '2.0.0'; max_version = '2.9.9'
        resources = @("lua/$($_.Name)"); checksums = @{ "lua/$($_.Name)" = $digest }
        args = @('--dpi-desync=auto'); description = $_.Name
    }
}
@{ schema = 1; profiles = $profiles } | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $Pkg 'profiles.json')

# Манифест v1 (digest/размер, пределы состава) — общий упаковщик.
go run ./cmd/pack-module -dir $Pkg -id zapret2 -version $Version `
    -kind service -entry 'bin/winws2.exe' -os windows -arch amd64 `
    -provides zapret2.dpi -out $Out
if ($LASTEXITCODE -ne 0) { throw 'pack-module не собрал пакет' }
Write-Host ('пакет: ' + (Resolve-Path $Out))
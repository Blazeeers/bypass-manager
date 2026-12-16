# tools/pack.ps1 — артефакты выпуска (QR16): сборка бинарников и пакета
# (манифест + контрольные суммы) в dist/. Публичный релиз не создаётся.
#
# Использование: pwsh -File tools/pack.ps1 [-Version <v>] [-Out <каталог>]
[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$Out = "dist"
)
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

# Сборка бинарников для текущей ОС.
New-Item -ItemType Directory -Path 'bin' -Force | Out-Null
$suffix = if ($env:OS -eq 'Windows_NT') { '.exe' } else { '' }
foreach ($name in 'bypass-manager', 'bypass-ctl', 'bypass-updater') {
    go build -trimpath -o ("bin/" + $name + $suffix) ("./cmd/" + $name)
    if ($LASTEXITCODE -ne 0) { throw ("сборка " + $name + " failed") }
}

# Пакет: манифест + контрольные суммы (версия по умолчанию — версия сборки).
$packArgs = @('run', './cmd/pack', '-src', 'bin', '-out', $Out)
if ($Version -ne '') { $packArgs += @('-version', $Version) }
go @packArgs
if ($LASTEXITCODE -ne 0) { throw 'pack failed' }
Write-Host ("артефакты: " + (Resolve-Path $Out))
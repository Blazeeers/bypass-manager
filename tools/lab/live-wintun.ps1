#requires -Version 5.1
[CmdletBinding()]
param([string]$Bin, [string]$Archive)
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) ("bm-live-" + [guid]::NewGuid().ToString("N"))
$null = New-Item -ItemType Directory -Path $root
$profileDir = Join-Path $root 'profile'
$manager = Join-Path $root 'bypass-manager.exe'
$ctl = Join-Path $root 'bypass-ctl.exe'
$adapter = 'bypass-tun-' + [guid]::NewGuid().ToString('N').Substring(0,10)
$daemon = $null
$requested = $false
function Wait-BMAdapter([bool]$Present) {
    for ($i=0; $i -lt 40; $i++) {
        try {
            $matchesNow = @(Get-NetAdapter -IncludeHidden -ErrorAction Stop | Where-Object { $_.Name -eq $adapter })
        } catch {
            # ERROR_KEY_DELETED (1018) during Wintun teardown. An error is
            # never evidence of removal. Demand a successful enumeration.
            if ($i -eq 39 -or (($_.Exception.HResult -band 0xffff) -ne 1018 -and
                $_.FullyQualifiedErrorId -notmatch '1018|800703FA' -and
                $_.Exception.Message -notmatch 'registry key.*marked for deletion')) { throw }
            Start-Sleep -Milliseconds 250
            continue
        }
        if ($Present -and $matchesNow.Count -eq 1) {
            $matchesNow | Select-Object Name, InterfaceDescription, InterfaceIndex, Status
            return
        }
        if (!$Present -and $matchesNow.Count -eq 0) { return }
        Start-Sleep -Milliseconds 250
    }
    throw "Adapter $adapter expected present=$Present"
}
try {
    if (!$Bin) {
        Push-Location (Join-Path $PSScriptRoot '../..')
        try {
            go build -trimpath -o $manager ./cmd/bypass-manager
            if ($LASTEXITCODE) { throw 'manager build failed' }
            go build -trimpath -o $ctl ./cmd/bypass-ctl
            if ($LASTEXITCODE) { throw 'ctl build failed' }
        } finally { Pop-Location }
    } else {
        Copy-Item (Join-Path $Bin 'bypass-manager.exe') $manager
        Copy-Item (Join-Path $Bin 'bypass-ctl.exe') $ctl
    }
    if (!$Archive) {
        $Archive = Join-Path $root 'wintun.zip'
        Invoke-WebRequest -UseBasicParsing -Uri 'https://www.wintun.net/builds/wintun-0.14.1.zip' -OutFile $Archive
    }
    if ((Get-FileHash $Archive -Algorithm SHA256).Hash -ne '07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51') { throw 'Wintun archive mismatch' }
    Expand-Archive -LiteralPath $Archive -DestinationPath $root
    $dll = Join-Path $root 'wintun/bin/amd64/wintun.dll'
    if ((Get-AuthenticodeSignature -FilePath $dll).Status -ne 'Valid') { throw 'Invalid Wintun signature' }
    Copy-Item $dll (Join-Path $root 'wintun.dll')
    Wait-BMAdapter $false
    $daemon = Start-Process -FilePath $manager -ArgumentList @('serve','-data-dir',('"'+$profileDir+'"')) -PassThru -NoNewWindow
    for ($i=0; $i -lt 100; $i++) {
        if ($daemon.HasExited) { throw 'daemon exited' }
        if (Test-Path (Join-Path $profileDir 'endpoint.json')) { break }
        Start-Sleep -Milliseconds 100
    }
    & $ctl status -data-dir $profileDir | Out-Null
    if ($LASTEXITCODE) { throw 'daemon unavailable' }
    $requested = $true
    & $ctl elevated -data-dir $profileDir -operation tun_create -name $adapter
    if ($LASTEXITCODE) { throw 'create or session start failed' }
    Start-Sleep -Seconds 2
    Wait-BMAdapter $true
    & $ctl elevated -data-dir $profileDir -operation tun_remove -name $adapter
    if ($LASTEXITCODE) { throw 'remove failed' }
    Wait-BMAdapter $false
    $requested = $false
    Write-Output 'PASS Wintun: create, session, adapter visible after reply, remove'
} finally {
    if ($daemon -and !$daemon.HasExited) {
        if ($requested) { & $ctl elevated -data-dir $profileDir -operation tun_remove -name $adapter }
        Stop-Process -Id $daemon.Id -Force -ErrorAction SilentlyContinue
        $null = $daemon.WaitForExit(5000)
    }
    if ($requested) { Wait-BMAdapter $false }
    Remove-Item -LiteralPath $root -Recurse -Force
}

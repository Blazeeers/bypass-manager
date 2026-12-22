#requires -Version 7.0
<#
live-wintun-split.ps1 — отдельный стенд tun_split на одноразовой Windows-машине.

Требует PowerShell 7 (pwsh): -Encoding utf8NoBOM и watcher запускаются тем же
исполняемым файлом pwsh 7.

ВНИМАНИЕ: стенд включает глобальный захват (sing-box auto_route) на время
TestWindowsSplitLab и при откате останавливает процессы sing-box/xray/
bypass-manager и удаляет новые адаптеры bypass-tun-* на этой машине.
Запускать ТОЛЬКО в одноразовой VM/GitHub-hosted раннере с правами
администратора, с явным -AllowGlobalCapture и guard одноразовой машины:
GITHUB_ACTIONS=true + RUNNER_ENVIRONMENT=github-hosted ИЛИ флаг -OneShotVM.
Обычный tools/lab/live-wintun.ps1 (два отдельных маршрута) этот сценарий не
запускает.

Режимы:
  (по умолчанию)  снимок ОС -> независимый watcher по сроку/смерти контроллера
                  -> go test TestWindowsSplitLab -> снимок после -> откат при
                  расхождении/сбое -> отчёт в -ResultsDir.
  -RestoreOnly    ручной откат из before-snapshot.json в -ResultsDir.
  -Watch          внутренний режим независимого сторожа.

Артефакты в -ResultsDir: before-adapter.json (Get-NetAdapter),
before-route.json (Get-NetRoute), before-ipinterface.json
(Get-NetIPInterface), before-dns.json (Get-DnsClientServerAddress), плюс
after-*-файлы, before/after-snapshot.json (нормализованные срезы для
сравнения), go-test.log, stand-journal.jsonl (журнал тестового VPN-выхода:
какая цель и через какой выход фактически ушла), watcher-*.txt, restore.log.

Откат вручную: pwsh -File tools/lab/live-wintun-split.ps1 -RestoreOnly -ResultsDir <каталог>
#>
[CmdletBinding()]
param(
    [switch]$AllowGlobalCapture,
    [switch]$OneShotVM,
    [switch]$Watch,
    [switch]$RestoreOnly,
    [string]$ResultsDir = '',
    [int]$DeadlineSeconds = 1500,
    [int]$ControllerPid = 0,
    [string]$RunId = ''
)
$ErrorActionPreference = 'Stop'

function Save-Snapshot {
    param([string]$Dir, [string]$Prefix)
    $ad = @(Get-NetAdapter -IncludeHidden -ErrorAction Stop | Select-Object Name, InterfaceDescription, Status, MacAddress, ifIndex, LinkSpeed)
    $rt = @(Get-NetRoute -ErrorAction Stop | Select-Object AddressFamily, DestinationPrefix, NextHop, InterfaceAlias, InterfaceIndex, RouteMetric, PolicyStore)
    $ip = @(Get-NetIPInterface -ErrorAction Stop | Select-Object AddressFamily, InterfaceAlias, InterfaceIndex, NlMtu, InterfaceMetric, Dhcp, ConnectionState, PolicyStore)
    $dn = @(Get-DnsClientServerAddress -ErrorAction Stop | Select-Object InterfaceAlias, InterfaceIndex, AddressFamily, ServerAddresses)
    $ad | ConvertTo-Json -Depth 5 | Set-Content -Path (Join-Path $Dir "$Prefix-adapter.json") -Encoding utf8NoBOM
    $rt | ConvertTo-Json -Depth 5 | Set-Content -Path (Join-Path $Dir "$Prefix-route.json") -Encoding utf8NoBOM
    $ip | ConvertTo-Json -Depth 5 | Set-Content -Path (Join-Path $Dir "$Prefix-ipinterface.json") -Encoding utf8NoBOM
    $dn | ConvertTo-Json -Depth 5 | Set-Content -Path (Join-Path $Dir "$Prefix-dns.json") -Encoding utf8NoBOM
    $combined = [ordered]@{
        adapter     = @($ad | ForEach-Object { "$($_.Name)|$($_.InterfaceDescription)|$($_.Status)|$($_.ifIndex)" } | Sort-Object)
        route       = @($rt | Where-Object { $_.PolicyStore -eq 'ActiveStore' } | ForEach-Object { "$($_.AddressFamily)|$($_.DestinationPrefix)|$($_.NextHop)|$($_.InterfaceAlias)|$($_.RouteMetric)" } | Sort-Object)
        ipinterface = @($ip | Where-Object { $_.PolicyStore -eq 'ActiveStore' } | ForEach-Object { "$($_.AddressFamily)|$($_.InterfaceAlias)|$($_.NlMtu)|$($_.InterfaceMetric)|$($_.Dhcp)" } | Sort-Object)
        dns         = @($dn | ForEach-Object { "$($_.InterfaceAlias)|$($_.AddressFamily)|$($_.ServerAddresses -join ',')" } | Sort-Object)
    }
    $combined | ConvertTo-Json -Depth 4 | Set-Content -Path (Join-Path $Dir "$Prefix-snapshot.json") -Encoding utf8NoBOM
    return $combined
}

function Compare-Snapshot {
    param([string]$Dir, [string]$A, [string]$B)
    $x = Get-Content -Path (Join-Path $Dir "$A-snapshot.json") -Raw | ConvertFrom-Json
    $y = Get-Content -Path (Join-Path $Dir "$B-snapshot.json") -Raw | ConvertFrom-Json
    $lines = @()
    foreach ($k in @('adapter', 'route', 'ipinterface', 'dns')) {
        $d = @(Compare-Object -ReferenceObject @($x.$k) -DifferenceObject @($y.$k))
        if ($d.Count -gt 0) {
            $lines += "DIFF $k"
            foreach ($item in $d) { $lines += "  $($item.SideIndicator) $($item.InputObject)" }
        }
    }
    return $lines
}

function Invoke-RestoreFromSnapshot {
    param([string]$Dir, [string]$Prefix = 'before', [string]$Reason = 'manual')
    $log = Join-Path $Dir 'restore.log'
    function Write-Log([string]$m) {
        "$((Get-Date).ToString('o')) [$Reason] $m" | Add-Content -Path $log -Encoding utf8NoBOM
    }
    $beforePath = Join-Path $Dir "$Prefix-snapshot.json"
    if (-not (Test-Path $beforePath)) { Write-Log 'no snapshot file'; return $false }
    $before = Get-Content -Path $beforePath -Raw | ConvertFrom-Json
    Write-Log 'start restore'

    # 1. Остановить процессы стенда (на одноразовой машине других нет).
    foreach ($n in @('sing-box.exe', 'xray.exe', 'bypass-manager.exe')) {
        $procs = @(Get-CimInstance Win32_Process -Filter "Name='$n'" -ErrorAction SilentlyContinue)
        foreach ($p in $procs) {
            try {
                Stop-Process -Id $p.ProcessId -Force -ErrorAction Stop
                Write-Log "killed $n pid=$($p.ProcessId)"
            } catch {
                Write-Log "kill $n pid=$($p.ProcessId): $_"
            }
        }
    }
    Start-Sleep -Seconds 2

    # 2. Удалить адаптеры bypass-tun-* (их не было в исходном снимке).
    $baseAdapters = @($before.adapter)
    $owned = @(Get-NetAdapter -IncludeHidden -ErrorAction SilentlyContinue | Where-Object { $_.Name -like 'bypass-tun-*' })
    foreach ($a in $owned) {
        $present = @($baseAdapters | Where-Object { $_ -like ($a.Name + '|*') })
        if ($present.Count -gt 0) { continue }
        try {
            try {
                Disable-NetAdapter -Name $a.Name -Confirm:$false -ErrorAction Stop
            } catch {
                Write-Log "disable adapter $($a.Name) (continuing to remove): $_"
            }
            Remove-NetAdapter -Name $a.Name -Confirm:$false -Force -ErrorAction Stop
            Write-Log "removed adapter $($a.Name)"
        } catch {
            Write-Log "remove adapter $($a.Name): $_"
        }
    }
    Start-Sleep -Seconds 1

    # 3. Маршруты: снять маршруты адаптеров стенда, вернуть пропавшие из снимка.
    $routesNow = @(Get-NetRoute -PolicyStore ActiveStore -ErrorAction SilentlyContinue)
    foreach ($r in @($routesNow | Where-Object { $_.InterfaceAlias -like 'bypass-tun-*' })) {
        try {
            Remove-NetRoute -DestinationPrefix $r.DestinationPrefix -InterfaceIndex $r.InterfaceIndex -NextHop $r.NextHop -Confirm:$false -ErrorAction Stop
            Write-Log "removed route $($r.DestinationPrefix) via $($r.InterfaceAlias)"
        } catch {
            Write-Log "remove route $($r.DestinationPrefix): $_"
        }
    }
    $curRoutes = @(Get-NetRoute -PolicyStore ActiveStore -ErrorAction SilentlyContinue | ForEach-Object { "$($_.AddressFamily)|$($_.DestinationPrefix)|$($_.NextHop)|$($_.InterfaceAlias)|$($_.RouteMetric)" })
    foreach ($line in @($before.route)) {
        if ($curRoutes -contains $line) { continue }
        $p = $line -split '\|', 5
        if ($p.Count -lt 5) { continue }
        $alias = $p[3]
        if ([string]::IsNullOrEmpty($alias) -or $alias -like 'bypass-tun-*') { continue }
        $adapter = Get-NetAdapter -Name $alias -IncludeHidden -ErrorAction SilentlyContinue
        if (-not $adapter) { continue }
        $nextHop = $p[2]
        if ([string]::IsNullOrEmpty($nextHop)) { if ($p[0] -eq 'IPv6') { $nextHop = '::' } else { $nextHop = '0.0.0.0' } }
        try {
            New-NetRoute -DestinationPrefix $p[1] -InterfaceIndex $adapter.ifIndex -NextHop $nextHop -RouteMetric ([int]$p[4]) -PolicyStore ActiveStore -ErrorAction Stop | Out-Null
            Write-Log "restored route $($p[1]) via $alias metric $($p[4])"
        } catch {
            Write-Log "restore route $line : $_"
        }
    }

    # 4. DNS: у Set-DnsClientServerAddress нет AddressFamily — вызов на IPv4 и
    # IPv6 перетирает другой семейство. Группируем снимок по интерфейсу и
    # выставляем объединённый список v4+v6 одним вызовом.
    $wantByAlias = [ordered]@{}
    foreach ($line in @($before.dns)) {
        $p = $line -split '\|', 3
        if ($p.Count -lt 3) { continue }
        $alias = $p[0]
        if ([string]::IsNullOrEmpty($alias) -or $alias -like 'bypass-tun-*') { continue }
        if (-not $wantByAlias.Contains($alias)) { $wantByAlias[$alias] = New-Object System.Collections.Generic.List[string] }
        if ($p[2] -ne '') {
            foreach ($s in ($p[2] -split ',')) {
                if ($s -and -not $wantByAlias[$alias].Contains($s)) { $wantByAlias[$alias].Add($s) }
            }
        }
    }
    $curDns = @(Get-DnsClientServerAddress -ErrorAction SilentlyContinue)
    foreach ($alias in @($wantByAlias.Keys)) {
        $adapter = Get-NetAdapter -Name $alias -IncludeHidden -ErrorAction SilentlyContinue
        if (-not $adapter) { continue }
        $want = @($wantByAlias[$alias] | Sort-Object)
        $cur = @($curDns | Where-Object { $_.InterfaceAlias -eq $alias } | ForEach-Object { @($_.ServerAddresses) } | Where-Object { $_ -ne $null -and $_ -ne '' } | Sort-Object -Unique)
        if ((@($cur) -join ',') -eq ($want -join ',')) { continue }
        try {
            if ($want.Count -eq 0) {
                Set-DnsClientServerAddress -InterfaceAlias $alias -ResetServerAddresses -ErrorAction Stop
            } else {
                Set-DnsClientServerAddress -InterfaceAlias $alias -ServerAddresses $want -ErrorAction Stop
            }
            Write-Log "restored dns $alias -> $($want -join ',')"
        } catch {
            Write-Log "restore dns $alias (want $($want -join ',')): $_"
        }
    }
    Write-Log 'done restore'
    return $true
}

function Invoke-WatcherRestore {
    param([string]$Dir, [string]$Reason)
    $null = Invoke-RestoreFromSnapshot -Dir $Dir -Prefix 'before' -Reason $Reason
    Start-Sleep -Seconds 2
    $null = Save-Snapshot -Dir $Dir -Prefix 'watcher-restored'
    $diff = @(Compare-Snapshot -Dir $Dir -A 'before' -B 'watcher-restored')
    $report = Join-Path $Dir 'watcher-restore.txt'
    if ($diff.Count -eq 0) {
        "OK $((Get-Date).ToString('o')) [$Reason] restored; snapshot matches before" | Set-Content -Path $report -Encoding utf8NoBOM
        return 0
    }
    "DIFF $((Get-Date).ToString('o')) [$Reason] restored; snapshot differs:" | Set-Content -Path $report -Encoding utf8NoBOM
    $diff | Add-Content -Path $report -Encoding utf8NoBOM
    return 1
}

# --- Внутренний режим независимого сторожа ---------------------------------
if ($Watch) {
    if (-not $ResultsDir) { throw 'watch: -ResultsDir обязателен' }
    $doneFile = Join-Path $ResultsDir 'done.flag'
    $restoredFile = Join-Path $ResultsDir 'restored.flag'
    $wdLog = Join-Path $ResultsDir 'watcher.log'
    "$((Get-Date).ToString('o')) watcher start run=$RunId controller=$ControllerPid deadline=${DeadlineSeconds}s" | Add-Content -Path $wdLog -Encoding utf8NoBOM
    $deadline = (Get-Date).AddSeconds($DeadlineSeconds)
    while ((Get-Date) -lt $deadline) {
        if (Test-Path $doneFile) {
            "$((Get-Date).ToString('o')) done flag found; watcher exits" | Add-Content -Path $wdLog -Encoding utf8NoBOM
            exit 0
        }
        if ($ControllerPid -gt 0 -and -not (Get-Process -Id $ControllerPid -ErrorAction SilentlyContinue)) {
            Start-Sleep -Seconds 2
            if (Test-Path $doneFile) { exit 0 }
            "$((Get-Date).ToString('o')) controller $ControllerPid gone without done.flag: restoring" | Add-Content -Path $wdLog -Encoding utf8NoBOM
            $rc = Invoke-WatcherRestore -Dir $ResultsDir -Reason 'controller-died'
            "$((Get-Date).ToString('o')) restored rc=$rc" | Add-Content -Path $wdLog -Encoding utf8NoBOM
            "$((Get-Date).ToString('o')) restored rc=$rc" | Set-Content -Path $restoredFile -Encoding utf8NoBOM
            exit $rc
        }
        Start-Sleep -Milliseconds 500
    }
    if (-not (Test-Path $doneFile)) {
        "$((Get-Date).ToString('o')) deadline passed: restoring" | Add-Content -Path $wdLog -Encoding utf8NoBOM
        $rc = Invoke-WatcherRestore -Dir $ResultsDir -Reason 'deadline'
        "$((Get-Date).ToString('o')) restored rc=$rc" | Add-Content -Path $wdLog -Encoding utf8NoBOM
        "$((Get-Date).ToString('o')) restored rc=$rc" | Set-Content -Path $restoredFile -Encoding utf8NoBOM
        exit $rc
    }
    exit 0
}

# --- Ручной откат ------------------------------------------------------------
if ($RestoreOnly) {
    if (-not $ResultsDir -or -not (Test-Path (Join-Path $ResultsDir 'before-snapshot.json'))) {
        throw 'RestoreOnly: нужен -ResultsDir с before-snapshot.json'
    }
    if (-not (Test-Path (Join-Path $ResultsDir 'restore.log'))) { 'restore.log не найден — будет создан' | Out-Null }
    $ok = Invoke-RestoreFromSnapshot -Dir $ResultsDir -Prefix 'before' -Reason 'manual-restore'
    Save-Snapshot -Dir $ResultsDir -Prefix 'after-restore' | Out-Null
    $diff = @(Compare-Snapshot -Dir $ResultsDir -A 'before' -B 'after-restore')
    if ($diff.Count -gt 0) { $diff | ForEach-Object { Write-Host $_ }; exit 1 }
    Write-Output ("PASS restore: состояние совпадает со снимком ($ResultsDir)")
    exit 0
}

# --- Основной режим ----------------------------------------------------------
if (-not $AllowGlobalCapture) {
    throw 'live-wintun-split: глобальный захват разрешён только с явным флагом -AllowGlobalCapture в одноразовой Windows VM'
}
$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($id)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'live-wintun-split: требуется процесс с правами администратора (одноразовая Windows VM)'
}
# Guard одноразовой машины до снимков: откат останавливает процессы
# sing-box/xray/bypass-manager и удаляет новые bypass-tun-*, поэтому на
# рабочей машине запуск запрещён, пока не подтверждён GitHub-hosted раннер
# или явный флаг -OneShotVM.
$githubHosted = ($env:GITHUB_ACTIONS -eq 'true' -and $env:RUNNER_ENVIRONMENT -eq 'github-hosted')
if (-not $OneShotVM -and -not $githubHosted) {
    throw 'live-wintun-split: нужен одноразовый стенд — GitHub-hosted раннер (GITHUB_ACTIONS=true, RUNNER_ENVIRONMENT=github-hosted) или явный -OneShotVM'
}
if (-not $ResultsDir) {
    $ResultsDir = Join-Path ([IO.Path]::GetTempPath()) ('bm-split-lab-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
}
$null = New-Item -ItemType Directory -Path $ResultsDir -Force
$ResultsDir = (Resolve-Path -LiteralPath $ResultsDir).Path
if (-not $RunId) { $RunId = 'split-' + [guid]::NewGuid().ToString('N').Substring(0, 8) }
$doneFile = Join-Path $ResultsDir 'done.flag'
$restoredFile = Join-Path $ResultsDir 'restored.flag'
Remove-Item -LiteralPath $doneFile, $restoredFile -Force -ErrorAction SilentlyContinue

Write-Host "live-wintun-split: run=$RunId results=$ResultsDir"
$null = Save-Snapshot -Dir $ResultsDir -Prefix 'before'

# Независимый сторож: отдельный процесс, свой срок; при смерти контроллера без
# done.flag или по сроку восстанавливает снимок сам.
$wdOut = Join-Path $ResultsDir 'watcher-out.txt'
$wdErr = Join-Path $ResultsDir 'watcher-err.txt'
$wdArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $PSCommandPath + '"'),
    '-Watch', '-ResultsDir', ('"' + $ResultsDir + '"'), '-DeadlineSeconds', "$DeadlineSeconds",
    '-ControllerPid', "$PID", '-RunId', ('"' + $RunId + '"'))
$watcherExe = (Get-Process -Id $PID).Path
$watcher = Start-Process $watcherExe -ArgumentList $wdArgs -WindowStyle Hidden -PassThru -RedirectStandardOutput $wdOut -RedirectStandardError $wdErr
Start-Sleep -Milliseconds 1000
if ($null -eq (Get-Process -Id $watcher.Id -ErrorAction SilentlyContinue)) {
    throw "независимый сторож не запустился (PID $($watcher.Id)): см. $wdErr"
}
Write-Host "watcher PID=$($watcher.Id), deadline=${DeadlineSeconds}s"

$testExit = 1
$testError = ''
try {
    if (-not $env:BM_COMPONENTS) {
        $dest = Join-Path $ResultsDir 'components'
        & (Join-Path $PSScriptRoot 'get-components.ps1') -Destination $dest
        $env:BM_COMPONENTS = $dest
    }
    $env:BM_SPLIT_LAB = '1'
    $env:BM_SPLIT_LAB_JOURNAL = Join-Path $ResultsDir 'stand-journal.jsonl'
    foreach ($k in @('HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY', 'NO_PROXY', 'http_proxy', 'https_proxy', 'all_proxy', 'no_proxy')) {
        Remove-Item -Path ("Env:" + $k) -ErrorAction SilentlyContinue
    }
    Push-Location (Join-Path $PSScriptRoot '../..')
    try {
        $log = Join-Path $ResultsDir 'go-test.log'
        & go test -v -count=1 -tags "integration components" -run '^TestWindowsSplitLab$' -timeout 20m ./tests/integration 2>&1 | Tee-Object -FilePath $log
        $testExit = $LASTEXITCODE
    } finally {
        Pop-Location
    }
} catch {
    $testError = "$_"
    $testExit = 1
    $testError | Set-Content -Path (Join-Path $ResultsDir 'test-error.txt') -Encoding utf8NoBOM
} finally {
    $null = Save-Snapshot -Dir $ResultsDir -Prefix 'after-test'
    $diff = @(Compare-Snapshot -Dir $ResultsDir -A 'before' -B 'after-test')
    $restored = $false
    if ($testExit -ne 0 -or $diff.Count -gt 0) {
        Write-Host 'live-wintun-split: откат снимка (сбой теста или расхождение состояния)'
        $null = Invoke-RestoreFromSnapshot -Dir $ResultsDir -Prefix 'before' -Reason ("post-test exit=$testExit diff=$($diff.Count)")
        $restored = $true
        Start-Sleep -Seconds 2
        $null = Save-Snapshot -Dir $ResultsDir -Prefix 'after-restore'
        $diffAfter = @(Compare-Snapshot -Dir $ResultsDir -A 'before' -B 'after-restore')
    } else {
        $diffAfter = @()
    }
    (Get-Date).ToString('o') | Set-Content -Path $doneFile -Encoding utf8NoBOM
    if ($watcher) {
        $null = $watcher.WaitForExit(15000)
        if ($null -ne (Get-Process -Id $watcher.Id -ErrorAction SilentlyContinue)) {
            Stop-Process -Id $watcher.Id -Force -ErrorAction SilentlyContinue
        }
    }
    $summary = [ordered]@{
        run_id         = $RunId
        test_exit      = $testExit
        test_error     = $testError
        snapshot_diff  = $diff
        restored       = $restored
        diff_after_restore = $diffAfter
        deadline_seconds = $DeadlineSeconds
        go_test_timeout = '20m'
        journal        = (Join-Path $ResultsDir 'stand-journal.jsonl')
        go_test_log    = (Join-Path $ResultsDir 'go-test.log')
        results_dir    = $ResultsDir
        finished       = (Get-Date).ToString('o')
    }
    $summary | ConvertTo-Json -Depth 6 | Set-Content -Path (Join-Path $ResultsDir 'summary.json') -Encoding utf8NoBOM
    $summary | ConvertTo-Json -Depth 6 | Write-Host
}

if ($testExit -ne 0) { exit $testExit }
if (@(Compare-Snapshot -Dir $ResultsDir -A 'before' -B 'after-test').Count -gt 0) { exit 1 }
if (@(Compare-Snapshot -Dir $ResultsDir -A 'before' -B 'after-test').Count -eq 0) {
    if (-not (Select-String -Path (Join-Path $ResultsDir 'go-test.log') -Pattern 'PASS Windows tun_split lab' -Quiet)) {
        Write-Host 'live-wintun-split: в go-test.log нет подтверждающей строки PASS'
        exit 1
    }
}
Write-Output "PASS live-wintun-split: стенд пройден; снимок ОС совпадает с исходным; журнал: $(Join-Path $ResultsDir 'stand-journal.jsonl')"

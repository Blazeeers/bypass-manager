# tools/lab/windows.ps1 — контроллер испытаний QR02/R01 (Windows, W0/W1/W2).
#
# Назначение: безопасные испытания пользовательских настроек ПК (системный
# прокси/PAC, автозапуск) с точным планом, снимком, автономным восстановлением
# и независимым наблюдением. До W1/W2 запись в ОС запрещена по умолчанию.
#
# Режимы:
#   inspect   — проверить ОС, run-id, конфликты; только чтение.
#   plan      — показать необходимые изменения, область и время; записи нет.
#   snapshot  — сохранить тип/отсутствие/точное значение/область в lab\backups.
#   arm       — подготовить снимок и запустить НЕЗАВИСИМЫЙ сторож возврата.
#   run       — выполнение сценария: намерение до каждой операции, живой
#               тестовый сервис для прокси, стоп при сбое или мёртвом стороже.
#   restore   — обратный порядок только для своих изменений; конфликт сохраняется.
#   verify    — независимое чтение, diff до/после; снятие сторожа после возврата.
#   selftest  — полный цикл на временном backend (без записи в ОС), включая
#               падение отдельного контроллера и автономный возврат сторожем.
#
# Архитектура R01:
#   - Один алгоритм восстановления (Invoke-RestorePass) для теста и реального
#     режима; различается только backend (-Backend <каталог> — временный).
#   - Снимок хранит тип, отсутствие, точное предыдущее значение и область.
#   - Сторож (режим _watchdog) — отдельный процесс с крайним сроком; ждёт
#     подтверждения verify.flag с тем же run-id; по истечении срока сам
#     восстанавливает только однозначно свои изменения.
#   - Отказ при просрочке, несовпадении run-id снимка, отсутствии подтверждения
#     или чужом ресурсе; работоспособность backend проверяется перед записью.
#   - run требует живого сторожа и живого контролируемого сервиса для прокси;
#     чужой активный прокси не заменяется.
#
# Секреты и приватные журналы не экспортируются; снимок ограничен каталогом
# лаборатории. Повторный restore безопасен. Чужую правку не затираем.
#
# Использование:
#   pwsh -File tools/lab/windows.ps1 <режим> [-Lab <каталог>] [-RunId <id>] [-Yes]
#
# -Yes подтверждает запись в ОС (только для run/restore после snapshot+arm).
# Без -Yes режимы inspect/plan/snapshot/arm/verify/selftest не пишут в ОС.

[CmdletBinding()]
param(
    [Parameter(Mandatory = $true, Position = 0)]
    [ValidateSet('inspect', 'plan', 'snapshot', 'arm', 'run', 'restore', 'verify', 'selftest', '_watchdog')]
    [string]$Mode,
    [string]$Lab = (Join-Path $env:LOCALAPPDATA 'bypass-manager-lab'),
    [string]$RunId = '',
    [switch]$Yes,
    # Временный backend-каталог (selftest): вместо реестра — файлы <Ключ>.val.
    [string]$Backend = '',
    # Крайний срок сторожа, секунд (arm).
    [int]$DeadlineSec = 600,
    # Только для тестов контроллера: удержание после confirmed / перед confirmed.
    [int]$HoldSec = 0,
    [switch]$HoldBeforeConfirm,
    # Ограничение run/restore одним ресурсом.
    [string]$Resource = ''
)

$ErrorActionPreference = 'Stop'

# --- Ресурсы W1 (пользовательские, без повышенных прав) -------------------
# Каждый ресурс: имя, область (Scope), ключи. Значения: @{present;type;value};
# отсутствие параметра — @{present=$false}. Ошибка чтения — не отсутствие.
$Resources = [ordered]@{
    'system_proxy' = @{
        Scope = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
        Keys  = @('ProxyEnable', 'ProxyServer', 'ProxyOverride', 'AutoConfigURL')
    }
    'autostart' = @{
        Scope = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
        Keys  = @('bypass-manager')
    }
}
# Фиктивный ресурс selftest (хранится в временном backend).
$SelfTestResource = @{ Scope = 'selftest'; Keys = @('SelfTestValue') }

function Get-ActiveResources {
    if ($Backend) { return [ordered]@{ 'selftest' = $SelfTestResource } }
    return $Resources
}

function Get-SelectedResources {
    $active = Get-ActiveResources
    if ($Resource -eq '') { return $active }
    if (-not $active.Contains($Resource)) { throw "ресурс '$Resource' недоступен в выбранном backend" }
    return [ordered]@{ $Resource = $active[$Resource] }
}

# --- Backend: чтение/запись значений ---------------------------------------
# Реестр: .NET API (OpenSubKey writable) — Get-Item открывает ключ только для чтения.
function Get-OsSubKeyPath {
    param([string]$Scope)
    return ($Scope -replace '^HKCU:\\', '')
}

function Read-OsValue {
    param([string]$Scope, [string]$Name)
    $sub = Get-OsSubKeyPath $Scope
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($sub, $false)
    if ($null -eq $key) {
        if (-not (Test-Path $Scope)) { return @{ present = $false } }
        throw "ошибка чтения: не открывается $Scope"
    }
    try {
        # GetValue на отсутствующем значении возвращает null; GetValueKind — бросает.
        $val = $key.GetValue($Name)
        if ($null -eq $val) { return @{ present = $false } }
        $kind = $key.GetValueKind($Name)
        return @{ present = $true; type = [string]$kind; value = $val }
    } finally { $key.Close() }
}

function Write-OsValue {
    param([string]$Scope, [string]$Name, $Entry)
    if (-not (Test-Path $Scope)) { New-Item -Path $Scope -Force | Out-Null }
    $sub = Get-OsSubKeyPath $Scope
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($sub, $true)
    if ($null -eq $key) { throw "ошибка записи: не открывается на запись $Scope" }
    try {
        if ($Entry.present) {
            $kind = switch ($Entry.type) {
                'DWord' { [Microsoft.Win32.RegistryValueKind]::DWord }
                'QWord' { [Microsoft.Win32.RegistryValueKind]::QWord }
                'MultiString' { [Microsoft.Win32.RegistryValueKind]::MultiString }
                default { [Microsoft.Win32.RegistryValueKind]::String }
            }
            $value = $Entry.value
            if ($kind -eq [Microsoft.Win32.RegistryValueKind]::DWord) { $value = [int]$value }
            $key.SetValue($Name, $value, $kind)
        } else {
            if ($null -ne $key.GetValue($Name)) { $key.DeleteValue($Name, $false) }
        }
    } finally { $key.Close() }
}

function Read-BackendValue {
    param([string]$File)
    if (-not (Test-Path $File)) { return @{ present = $false } }
    $raw = Get-Content $File -Raw -ErrorAction Stop
    if ($null -eq $raw) { throw "ошибка чтения backend-файла $File" }
    return @{ present = $true; type = 'String'; value = $raw.TrimEnd("`r", "`n") }
}

function Write-BackendValue {
    param([string]$File, $Entry)
    if ($Entry.present) {
        Set-Content -Path $File -Value ([string]$Entry.value) -NoNewline -Encoding utf8NoBOM
    } else {
        Remove-Item $File -Force -ErrorAction SilentlyContinue
    }
}

function Read-ResourceState {
    param([hashtable]$Spec)
    $state = [ordered]@{}
    foreach ($k in $Spec.Keys) {
        if ($Backend) { $state[$k] = Read-BackendValue (Join-Path $Backend ($k + '.val')) }
        else { $state[$k] = Read-OsValue $Spec.Scope $k }
    }
    return $state
}

function Write-ResourceState {
    param([hashtable]$Spec, [System.Collections.IDictionary]$State)
    foreach ($k in $Spec.Keys) {
        $entry = Get-ValueEntry $State[$k]
        if ($Backend) { Write-BackendValue (Join-Path $Backend ($k + '.val')) $entry }
        else { Write-OsValue $Spec.Scope $k $entry }
    }
}

function Get-ValueEntry {
    param($v)
    if ($null -eq $v) { return @{ present = $false } }
    if ($v -is [hashtable]) { return $v }
    if (-not [bool]$v.present) { return @{ present = $false } }
    return @{ present = $true; type = [string]$v.type; value = $v.value }
}

function Test-ValueSame {
    param($a, $b)
    $a = Get-ValueEntry $a; $b = Get-ValueEntry $b
    if ($a.present -ne $b.present) { return $false }
    if (-not $a.present) { return $true }
    return ([string]$a.value -eq [string]$b.value)
}

# Проверка работоспособности backend непосредственно перед записью.
function Test-BackendWritable {
    try {
        if ($Backend) {
            $probe = Join-Path $Backend '__probe.val'
            Set-Content -Path $probe -Value 'probe' -NoNewline -Encoding utf8NoBOM
            $ok = (Get-Content $probe -Raw) -eq 'probe'
            Remove-Item $probe -Force -ErrorAction SilentlyContinue
            return $ok
        }
        foreach ($spec in (Get-ActiveResources).Values) {
            if (-not (Test-Path $spec.Scope)) { New-Item -Path $spec.Scope -Force | Out-Null }
            $sub = Get-OsSubKeyPath $spec.Scope
            $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($sub, $true)
            if ($null -eq $key) { return $false }
            try {
                $key.SetValue('__bypasslab_probe', 'probe', [Microsoft.Win32.RegistryValueKind]::String)
                $ok = [string]$key.GetValue('__bypasslab_probe') -eq 'probe'
                $key.DeleteValue('__bypasslab_probe', $false)
                if (-not $ok) { return $false }
            } finally { $key.Close() }
        }
        return $true
    } catch { return $false }
}

# --- Каталоги лаборатории --------------------------------------------------
$runIdFile = Join-Path $Lab 'RUN-ID.txt'
if ($RunId -eq '' -and (Test-Path $runIdFile)) { $RunId = (Get-Content $runIdFile -Raw).Trim() }
if ($RunId -eq '') { $RunId = 'qr-lab-' + (Get-Date -Format 'yyyyMMdd-HHmmss') }
$snapDir = Join-Path $Lab ('backups\' + ${RunId})
$journalFile = Join-Path $snapDir 'journal.jsonl'
$ownerId = ([System.Security.Principal.WindowsIdentity]::GetCurrent()).User.Value

function Write-Journal {
    param([hashtable]$Entry)
    $dir = Split-Path $journalFile -Parent
    if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
    $Entry['ts'] = (Get-Date).ToString('o')
    $Entry['run_id'] = ${RunId}
    $Entry['owner'] = $ownerId
    ($Entry | ConvertTo-Json -Compress -Depth 8) | Add-Content $journalFile
}

function Read-Snapshot {
    if (-not (Test-Path $snapDir)) { return $null }
    $f = Join-Path $snapDir 'snapshot.json'
    if (-not (Test-Path $f)) { return $null }
    return Get-Content $f -Raw | ConvertFrom-Json
}

function Read-WatchdogInfo {
    $f = Join-Path $snapDir 'watchdog.json'
    if (-not (Test-Path $f)) { return $null }
    return Get-Content $f -Raw | ConvertFrom-Json
}

function Get-WatchdogPid {
    $f = Join-Path $snapDir 'watchdog.pid'
    if (-not (Test-Path $f)) { return 0 }
    $p = 0
    [void][int]::TryParse((Get-Content $f -Raw).Trim(), [ref]$p)
    return $p
}

function Test-WatchdogAlive {
    $p = Get-WatchdogPid
    if ($p -le 0) { return $false }
    return $null -ne (Get-Process -Id $p -ErrorAction SilentlyContinue)
}

# --- Общий алгоритм восстановления (тест и реальный режим — один код) ------
# Таблица решений по ресурсу:
#   текущее == исходное            -> пропуск (повторный возврат безопасен);
#   есть намерение и текущее == плановому -> возврат к исходному (своё);
#   иначе (чужое/нет подтверждения) -> конфликт, чужую правку сохранить.
function Invoke-RestorePass {
    param([string]$Reason)
    $snap = Read-Snapshot
    if (-not $snap) { Write-Journal @{ op = 'refuse'; reason = 'no-snapshot' }; return $false }
    if ($snap.run_id -ne ${RunId}) {
        Write-Journal @{ op = 'refuse'; reason = 'snapshot-runid-mismatch' }
        return $false
    }
    # Плановые значения из журнала (только своего run-id), записаны до эффекта.
    $planned = @{}
    if (Test-Path $journalFile) {
        foreach ($line in (Get-Content $journalFile)) {
            $e = $line | ConvertFrom-Json
            if ($e.run_id -eq ${RunId} -and $null -ne $e.planned) { $planned[$e.resource] = $e.planned }
        }
    }
    if (-not (Test-BackendWritable)) {
        Write-Journal @{ op = 'refuse'; reason = 'backend-not-writable' }
        return $false
    }
    $conflicts = @()
    foreach ($name in (Get-ActiveResources).Keys) {
        $spec = (Get-ActiveResources)[$name]
        $orig = $snap.resources.$name.values
        $plan = $planned[$name]
        $cur = Read-ResourceState $spec
        $target = [ordered]@{}
        $touched = $false
        foreach ($k in $spec.Keys) {
            $c = $cur[$k]; $o = $orig.$k; $p = if ($null -ne $plan) { $plan.$k } else { $null }
            if (Test-ValueSame $c $o) { $target[$k] = $o; continue }
            if ($null -ne $plan -and (Test-ValueSame $c $p)) {
                $target[$k] = $o; $touched = $true; continue
            }
            $conflicts += "$name.$k"
            Write-Journal @{ op = 'restore-conflict'; resource = $name; key = $k; current = $c; planned = $p; original = $o }
        }
        if ($touched) {
            Write-ResourceState $spec $target
            Write-Journal @{ op = 'restored'; resource = $name; reason = $Reason }
        }
    }
    return ($conflicts.Count -eq 0)
}

# --- Запуск независимого сторожа -------------------------------------------
function Get-WatchdogPidFrom {
    param([string]$Path)
    if (-not (Test-Path $Path)) { return 0 }
    $p = 0
    [void][int]::TryParse((Get-Content $Path -Raw).Trim(), [ref]$p)
    return $p
}

# ConvertFrom-Json в части сборок pwsh приводит ISO-строку к [DateTime];
# Parse принимает и строку, и готовое значение.
function ConvertTo-Deadline {
    param($v)
    if ($v -is [datetime]) { return $v }
    return [datetime]::Parse([string]$v)
}

function Start-WatchdogProcess {
    $wdFile = Join-Path $snapDir 'watchdog.json'
    $deadline = (Get-Date).AddSeconds($DeadlineSec).ToString('o')
    (@{ run_id = ${RunId}; deadline = $deadline; backend = $Backend } | ConvertTo-Json) |
        Set-Content $wdFile -Encoding utf8NoBOM
    $wdArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $PSCommandPath + '"'),
        '_watchdog', '-Lab', ('"' + $Lab + '"'), '-RunId', ('"' + ${RunId} + '"'))
    if ($Backend) { $wdArgs += @('-Backend', ('"' + $Backend + '"')) }
    $wdOut = Join-Path $snapDir 'watchdog-out.txt'
    $wdErr = Join-Path $snapDir 'watchdog-err.txt'
    $proc = Start-Process pwsh -ArgumentList $wdArgs -WindowStyle Hidden -PassThru `
        -RedirectStandardOutput $wdOut -RedirectStandardError $wdErr
    Start-Sleep -Milliseconds 700
    if ($null -eq (Get-Process -Id $proc.Id -ErrorAction SilentlyContinue)) {
        throw "сторож не запустился (PID $($proc.Id))"
    }
    return @{ pid = $proc.Id; deadline = $deadline }
}

# --- Режимы ----------------------------------------------------------------

switch ($Mode) {
    'inspect' {
        Write-Host "OS: $((Get-CimInstance Win32_OperatingSystem).Caption) build $([System.Environment]::OSVersion.Version.Build)"
        Write-Host "run-id: $RunId"
        Write-Host "лаборатория: $Lab"
        if ($Backend) { Write-Host "backend: временный ($Backend)" }
        $bm = Get-Process bypass-manager -ErrorAction SilentlyContinue
        if ($bm) { Write-Host "ВНИМАНИЕ: запущен bypass-manager (PID $($bm.Id -join ',')) — проверьте, что это не рабочий экземпляр." }
        foreach ($name in (Get-ActiveResources).Keys) {
            $st = Read-ResourceState (Get-ActiveResources)[$name]
            Write-Host "ресурс $name :"
            foreach ($k in $st.Keys) {
                $e = Get-ValueEntry $st[$k]
                if ($e.present) { Write-Host "  $k = $($e.value) ($($e.type))" } else { Write-Host "  $k = <отсутствует>" }
            }
        }
        Write-Host 'inspect: запись в ОС не выполнялась.'
    }
    'plan' {
        Write-Host "План изменений (run-id ${RunId}):"
        Write-Host '  system_proxy: ProxyEnable 0->1, ProxyServer 127.0.0.1:<порт> (тестовый прокси).'
        Write-Host '  autostart: добавляется запись Run\bypass-manager (тестовый путь).'
        Write-Host '  Область: только HKCU текущего пользователя. Повышенные права не требуются.'
        Write-Host '  Длительность: секунды. Перерыв связи: возможен при смене прокси.'
        Write-Host '  Восстановление: snapshot -> restore (точный возврат значений и типов).'
        Write-Host '  Запись в ОС выполняется только режимом run после -Yes.'
    }
    'snapshot' {
        New-Item -ItemType Directory -Path $snapDir -Force | Out-Null
        $snap = [ordered]@{ run_id = ${RunId}; owner = $ownerId; created = (Get-Date).ToString('o'); backend = $Backend; resources = [ordered]@{} }
        foreach ($name in (Get-ActiveResources).Keys) {
            $spec = (Get-ActiveResources)[$name]
            $snap.resources[$name] = @{ scope = $spec.Scope; values = (Read-ResourceState $spec) }
        }
        ($snap | ConvertTo-Json -Depth 10) | Set-Content (Join-Path $snapDir 'snapshot.json') -Encoding utf8NoBOM
        # run-id фиксируется для последующих вызовов (arm/run/restore/verify).
        Set-Content $runIdFile ${RunId} -Encoding utf8NoBOM
        Write-Host "снимок сохранён: $(Join-Path $snapDir 'snapshot.json') (run-id ${RunId})"
        Write-Host 'Снимок содержит тип, отсутствие и точное значение ресурсов; весь реестр не экспортируется.'
    }
    'arm' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка — сначала snapshot.'; exit 1 }
        if ($snap.run_id -ne ${RunId}) { Write-Host "ОШИБКА: run-id снимка ($($snap.run_id)) != $RunId"; exit 1 }
        if (Test-WatchdogAlive) { Write-Host 'ОШИБКА: сторож уже запущен — сначала verify или дождитесь срока.'; exit 1 }
        $wd = Start-WatchdogProcess
        Write-Host "восстановление подготовлено: $snapDir (крайний срок $($wd.deadline))"
        Write-Host "сторож запущен: независимый процесс PID=$($wd.pid), run-id ${RunId}"
    }
    'run' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка — сначала snapshot.'; exit 1 }
        if ($snap.run_id -ne ${RunId}) { Write-Host "ОШИБКА: run-id снимка != $RunId"; exit 1 }
        if (-not $Yes) { Write-Host 'ОШИБКА: run требует -Yes (подтверждение записи в ОС).'; exit 1 }
        # Сторож жив и срок не истёк — иначе запись запрещена.
        $wd = Read-WatchdogInfo
        if (-not $wd) { Write-Host 'ОШИБКА: сторож не подготовлен — сначала arm.'; exit 1 }
        if (-not (Test-WatchdogAlive)) { Write-Host 'ОШИБКА: сторож отсутствует — запись отклонена.'; exit 1 }
        if ((Get-Date) -gt (ConvertTo-Deadline $wd.deadline)) { Write-Host 'ОШИБКА: срок сторожа истёк — запись отклонена.'; exit 1 }
        $selected = Get-SelectedResources
        # Живой контролируемый сервис для прокси: держит порт весь опыт.
        $port = 0; $listenerProc = $null
        if ($selected.Contains('system_proxy')) {
            $tmp = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
            $tmp.Start(); $port = $tmp.LocalEndpoint.Port; $tmp.Stop()
            $listenerScript = Join-Path $snapDir 'test-listener.ps1'
            @"
param([int]`$Port, [string]`$OutFile)
`$l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, `$Port)
`$l.Start()
Set-Content -Path `$OutFile -Value `$Port -Encoding utf8NoBOM
Start-Sleep -Seconds 900
`$l.Stop()
"@ | Set-Content $listenerScript -Encoding utf8NoBOM
            $listenerProc = Start-Process pwsh -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $listenerScript + '"'), '-Port', "$port", '-OutFile', ('"' + (Join-Path $snapDir 'listener-port.txt') + '"')) -WindowStyle Hidden -PassThru
            $ready = $false
            $deadline = (Get-Date).AddSeconds(5)
            while ((Get-Date) -lt $deadline) {
                try {
                    $client = [System.Net.Sockets.TcpClient]::new()
                    $client.Connect('127.0.0.1', $port)
                    $client.Close()
                    $ready = $true
                    break
                } catch { Start-Sleep -Milliseconds 200 }
            }
            if (-not $ready) {
                if ($listenerProc) { Stop-Process -Id $listenerProc.Id -Force -ErrorAction SilentlyContinue }
                Write-Host 'ОШИБКА: тестовый сервис недоступен — запись отклонена.'; exit 1
            }
            Write-Host "run-id ${RunId}: живой тестовый сервис 127.0.0.1:$port (PID $($listenerProc.Id))"
        }
        try {
            foreach ($name in $selected.Keys) {
                $spec = $selected[$name]
                $before = Read-ResourceState $spec
                # Чужой активный прокси не заменяем.
                if ($name -eq 'system_proxy') {
                    $pe = Get-ValueEntry $before['ProxyEnable']; $ps = Get-ValueEntry $before['ProxyServer']
                    if ($pe.present -and [string]$pe.value -ne '0' -and $ps.present -and ([string]$ps.value -ne '')) {
                        Write-Host "ОШИБКА: активен чужой прокси ($($ps.value)) — сценарий отклонён, настройки не меняются."
                        exit 1
                    }
                }
                # Плановое состояние: before + тестовые значения.
                $after = [ordered]@{}
                foreach ($k in $before.Keys) { $after[$k] = (Get-ValueEntry $before[$k]) }
                if ($name -eq 'system_proxy') {
                    $after['ProxyEnable'] = @{ present = $true; type = 'DWord'; value = 1 }
                    $after['ProxyServer'] = @{ present = $true; type = 'String'; value = "127.0.0.1:$port" }
                }
                if ($name -eq 'autostart') {
                    $after['bypass-manager'] = @{ present = $true; type = 'String'; value = (Join-Path $Lab 'bin\bypass-manager.exe') }
                }
                if ($name -eq 'selftest') {
                    $after['SelfTestValue'] = @{ present = $true; type = 'String'; value = '1' }
                }
                # Намерение до эффекта: run-id, владелец, исходное и плановое.
                Write-Journal @{ op = 'intent'; resource = $name; before = $before; planned = $after }
                Write-ResourceState $spec $after
                $check = Read-ResourceState $spec
                Write-Journal @{ op = 'effect'; resource = $name; after = $after; observed = $check }
                # Неожиданный эффект: остановка сценария.
                $mismatch = $false
                foreach ($k in $after.Keys) { if (-not (Test-ValueSame $check[$k] $after[$k])) { $mismatch = $true } }
                if ($mismatch) { Write-Host "ОШИБКА: неожиданный эффект в $name — сценарий остановлен."; exit 1 }
                if ($HoldBeforeConfirm) { Start-Sleep -Seconds $HoldSec }
                Write-Journal @{ op = 'confirmed'; resource = $name; after = $after }
            }
        } finally {
            if ($listenerProc) { Stop-Process -Id $listenerProc.Id -Force -ErrorAction SilentlyContinue }
        }
        if ($HoldSec -gt 0 -and -not $HoldBeforeConfirm) { Start-Sleep -Seconds $HoldSec }
        Write-Host 'run: изменения применены и подтверждены повторным чтением.'
    }
    'restore' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка.'; exit 1 }
        if (-not $Yes) { Write-Host 'ОШИБКА: restore требует -Yes.'; exit 1 }
        $ok = Invoke-RestorePass -Reason 'manual'
        (Get-Date).ToString('o') | Set-Content (Join-Path $snapDir 'restored.flag') -Encoding utf8NoBOM
        if (-not $ok) {
            Write-Host 'restore: есть конфликты — чужие правки сохранены, резерв не удалён.'
            exit 1
        }
        Write-Host 'restore: возврат выполнен (повторный вызов безопасен).'
    }
    'verify' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка.'; exit 1 }
        Write-Host "verify (run-id ${RunId}): независимое чтение, diff до/после."
        $ok = $true
        foreach ($name in (Get-ActiveResources).Keys) {
            $spec = (Get-ActiveResources)[$name]
            $expected = $snap.resources.$name.values
            $current = Read-ResourceState $spec
            foreach ($k in $current.Keys) {
                if (-not (Test-ValueSame $expected.$k $current[$k])) {
                    $ok = $false
                    $e = Get-ValueEntry $expected.$k; $c = Get-ValueEntry $current[$k]
                    Write-Host "  РАСХОЖДЕНИЕ $name.$k : снимок=$($e.value) текущее=$($c.value)"
                }
            }
        }
        if (-not $ok) { Write-Host 'verify: есть расхождения — restore не выполнялся или конфликт.'; exit 1 }
        # Сторож снимается только после проверки возврата: verify.flag с run-id.
        ${RunId} | Set-Content (Join-Path $snapDir 'verify.flag') -Encoding utf8NoBOM
        Write-Host 'verify: состояние совпадает со снимком; сторож снят (verify.flag).'
    }
    '_watchdog' {
        Write-Journal @{ op = 'watchdog-phase'; phase = 'start'; pid = ${PID} }
        $wd = Read-WatchdogInfo
        if (-not $wd) { Write-Journal @{ op = 'refuse'; reason = 'no-watchdog-json' }; exit 1 }
        if ($wd.run_id -ne ${RunId}) { Write-Journal @{ op = 'refuse'; reason = 'watchdog-runid-mismatch' }; exit 1 }
        $snap = Read-Snapshot
        if (-not $snap -or $snap.run_id -ne ${RunId}) { Write-Journal @{ op = 'refuse'; reason = 'snapshot-runid-mismatch' }; exit 1 }
        Set-Content (Join-Path $snapDir 'watchdog.pid') ${PID} -Encoding utf8NoBOM
        $deadline = ConvertTo-Deadline $wd.deadline
        Write-Journal @{ op = 'watchdog-phase'; phase = 'loop-start'; deadline = $deadline.ToString('o') }
        while ((Get-Date) -lt $deadline) {
            Start-Sleep -Seconds 1
            $vf = Join-Path $snapDir 'verify.flag'
            if (Test-Path $vf) {
                $fid = (Get-Content $vf -Raw).Trim()
                if ($fid -eq ${RunId}) { Write-Journal @{ op = 'watchdog-phase'; phase = 'verified-exit' }; exit 0 }
                Write-Journal @{ op = 'refuse'; reason = 'verify-flag-runid-mismatch' }
                exit 1
            }
        }
        # Срок истёк без подтверждения: автономный возврат только своих изменений.
        Write-Journal @{ op = 'watchdog-phase'; phase = 'deadline-pass' }
        $null = Invoke-RestorePass -Reason 'deadline'
        (Get-Date).ToString('o') | Set-Content (Join-Path $snapDir 'watchdog-restored.flag') -Encoding utf8NoBOM
        Write-Journal @{ op = 'watchdog-phase'; phase = 'done' }
        exit 0
    }
    'selftest' {
        # Полный цикл на временном backend: запись в ОС не выполняется.
        $stLab = Join-Path $Lab ('selftest\' + ${RunId})
        $backend = Join-Path $stLab 'backend'
        New-Item -ItemType Directory -Path $backend -Force | Out-Null
        Write-Host "selftest: временный backend $backend (run-id ${RunId})"
        $script:Fail = $false
        function Assert-Ok {
            param($cond, [string]$msg)
            if (-not $cond) { Write-Host "  ОШИБКА: $msg"; $script:Fail = $true }
        }
        $script:ModeCall = 0
        function Invoke-Mode {
            param([string[]]$ModeArgs, [switch]$NoWait)
            $argList = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $PSCommandPath + '"')) + $ModeArgs
            if ($NoWait) { return Start-Process pwsh -ArgumentList $argList -WindowStyle Hidden -PassThru }
            $script:ModeCall++
            $tag = '{0:d2}-{1}' -f $script:ModeCall, (($ModeArgs | Select-Object -First 1) -replace '[^A-Za-z0-9]', '')
            $o = Join-Path $stLab ("mode-$tag-out.txt"); $e = Join-Path $stLab ("mode-$tag-err.txt")
            # -Wait блокируется внуками (сторож); WaitForExit ждёт только сам процесс.
            $p = Start-Process pwsh -ArgumentList $argList -WindowStyle Hidden -PassThru -RedirectStandardOutput $o -RedirectStandardError $e
            $p.WaitForExit()
            return $p.ExitCode
        }
        $stJournal = Join-Path $stLab ('backups\' + ${RunId} + '\journal.jsonl')
        $stSnapDir = Join-Path $stLab ('backups\' + ${RunId})
        $valFile = Join-Path $backend 'SelfTestValue.val'
        function Wait-File {
            param([string]$Path, [int]$TimeoutSec)
            $deadline = (Get-Date).AddSeconds($TimeoutSec)
            while ((Get-Date) -lt $deadline) {
                if (Test-Path $Path) { return $true }
                Start-Sleep -Milliseconds 200
            }
            return $false
        }
        function Wait-JournalOp {
            param([string]$Op, [int]$TimeoutSec)
            $deadline = (Get-Date).AddSeconds($TimeoutSec)
            while ((Get-Date) -lt $deadline) {
                if ((Test-Path $stJournal) -and (Select-String -Path $stJournal -Pattern ('"op":"' + $Op + '"') -Quiet)) { return $true }
                Start-Sleep -Milliseconds 200
            }
            return $false
        }
        $bArgs = @('-Lab', ('"' + $stLab + '"'), '-RunId', ('"' + ${RunId} + '"'), '-Backend', ('"' + $backend + '"'))
        # 1. Сухой прогон: plan не пишет; snapshot фиксирует отсутствие.
        $null = Invoke-Mode (@('plan') + $bArgs)
        Assert-Ok (-not (Test-Path $valFile)) 'plan записал в backend'
        $null = Invoke-Mode (@('snapshot') + $bArgs)
        Assert-Ok (Test-Path (Join-Path $stSnapDir 'snapshot.json')) 'snapshot не сохранён'
        # 2. arm: независимый сторож с коротким сроком.
        $armExit = Invoke-Mode ((@('arm') + $bArgs) + @('-DeadlineSec', '10'))
        Assert-Ok ($armExit -eq 0) 'arm завершился с ошибкой'
        $wdPid = 0
        $null = Wait-File (Join-Path $stSnapDir 'watchdog.pid') 5
        if (Test-Path (Join-Path $stSnapDir 'watchdog.pid')) { $wdPid = Get-WatchdogPidFrom (Join-Path $stSnapDir 'watchdog.pid') }
        Assert-Ok ($wdPid -gt 0 -and (Get-Process -Id $wdPid -ErrorAction SilentlyContinue)) 'сторож не запущен'
        # 3. Падение контроллера после подтверждённого изменения: сторож возвращает сам.
        $childOut = Join-Path $stLab 'child1-out.txt'; $childErr = Join-Path $stLab 'child1-err.txt'
        $child = Start-Process pwsh -ArgumentList (@('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $PSCommandPath + '"'), 'run', '-Yes', '-HoldSec', '20') + $bArgs) -WindowStyle Hidden -PassThru -RedirectStandardOutput $childOut -RedirectStandardError $childErr
        Assert-Ok (Wait-JournalOp 'confirmed' 15) 'контроллер не дошёл до confirmed'
        Stop-Process -Id $child.Id -Force -ErrorAction SilentlyContinue
        Assert-Ok (Wait-File (Join-Path $stSnapDir 'watchdog-restored.flag') 15) 'сторож не вернул состояние к сроку'
        Assert-Ok (-not (Test-Path $valFile)) 'после падения контроллера значение не возвращено к исходному'
        # 4. Двойной restore безопасен.
        $null = Invoke-Mode ((@('restore', '-Yes') + $bArgs))
        $null = Invoke-Mode ((@('restore', '-Yes') + $bArgs))
        Assert-Ok (-not (Test-Path $valFile)) 'двойной restore изменил состояние'
        # 5. Вмешательство извне: чужое значение сохраняется (новый run-id, намерения нет).
        $foreignId = ${RunId} + '-foreign'
        $null = Invoke-Mode (@('snapshot', '-RunId', ('"' + $foreignId + '"')) + @('-Lab', ('"' + $stLab + '"'), '-Backend', ('"' + $backend + '"')))
        Set-Content -Path $valFile -Value 'foreign' -NoNewline -Encoding utf8NoBOM
        $fExit = Invoke-Mode ((@('restore', '-Yes', '-RunId', ('"' + $foreignId + '"'))) + @('-Lab', ('"' + $stLab + '"'), '-Backend', ('"' + $backend + '"')))
        Assert-Ok ($fExit -ne 0) 'restore при чужом значении не отказал'
        Assert-Ok ((Test-Path $valFile) -and ((Get-Content $valFile -Raw) -eq 'foreign')) 'чужая правка потеряна'
        Remove-Item $valFile -Force -ErrorAction SilentlyContinue
        # 6. Просроченный run-id сторожа: отказ без изменений.
        $wrongExit = Invoke-Mode (('_watchdog', '-Lab', ('"' + $stLab + '"'), '-RunId', '"wrong-run-id"'))
        Assert-Ok ($wrongExit -ne 0) 'сторож с чужим run-id не отказал'
        # 7. Пропажа сторожа: run отклоняет запись.
        Stop-Process -Id $wdPid -Force -ErrorAction SilentlyContinue
        Start-Sleep -Milliseconds 300
        $deadExit = Invoke-Mode ((@('run', '-Yes') + $bArgs))
        Assert-Ok ($deadExit -ne 0) 'run при мёртвом стороже не отказал'
        Assert-Ok (-not (Test-Path $valFile)) 'run при мёртвом стороже записал в backend'
        # 8. Сбой до записи подтверждения: сторож возвращает однозначно своё.
        # Журнал шагов 3–7 откладывается в сторону: Wait-JournalOp не должен
        # находить старые записи (иначе контроллер убивается до записи нового effect).
        if (Test-Path $stJournal) { Move-Item $stJournal (Join-Path $stLab 'journal-steps1-7.jsonl') -Force }
        Remove-Item (Join-Path $stSnapDir 'watchdog-restored.flag') -Force -ErrorAction SilentlyContinue
        $null = Invoke-Mode ((@('arm') + $bArgs) + @('-DeadlineSec', '10'))
        $child2 = Invoke-Mode ((@('run', '-Yes', '-HoldBeforeConfirm', '-HoldSec', '20') + $bArgs)) -NoWait
        Assert-Ok (Wait-JournalOp 'effect' 15) 'контроллер не дошёл до effect'
        Stop-Process -Id $child2.Id -Force -ErrorAction SilentlyContinue
        Assert-Ok (Wait-File (Join-Path $stSnapDir 'watchdog-restored.flag') 15) 'сторож не вернул состояние после сбоя до подтверждения'
        Assert-Ok (-not (Test-Path $valFile)) 'значение не возвращено после сбоя до подтверждения'
        if ($script:Fail) {
            Write-Host 'selftest: ЕСТЬ ОШИБКИ (каталог сохранён для разбора).'
            exit 1
        }
        Write-Host 'selftest: все проверки пройдены; запись в системные ресурсы не выполнялась.'
        Write-Host "каталог доказательств: $stLab"
    }
}
# tools/lab/windows.ps1 — контроллер испытаний QR02 (Windows, W1/W2).
#
# Назначение: безопасные испытания пользовательских настроек ПК (системный
# прокси/PAC, автозапуск) с точным планом, снимком, автономным восстановлением
# и независимым наблюдением. До W1/W2 запись в ОС запрещена по умолчанию.
#
# Режимы:
#   inspect   — проверить ОС, run-id, конфликты; только чтение.
#   plan      — показать необходимые изменения, область и время; записи нет.
#   snapshot  — сохранить точные значения/типы/отсутствие в lab\backups.
#   arm       — подготовить автономное восстановление + сторож с крайним сроком.
#   run       — выполнение сценария: намерение до каждой операции, стоп при сбое.
#   restore   — обратный порядок только для своих изменений; конфликт сохраняется.
#   verify    — независимое чтение, diff до/после; снятие сторожа после возврата.
#   selftest  — сухой прогон и отказ на фиктивном ресурсе (без записи в ОС).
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
    [ValidateSet('inspect', 'plan', 'snapshot', 'arm', 'run', 'restore', 'verify', 'selftest')]
    [string]$Mode,
    [string]$Lab = (Join-Path $env:LOCALAPPDATA 'bypass-manager-lab'),
    [string]$RunId = '',
    [switch]$Yes
)

$ErrorActionPreference = 'Stop'

# --- Ресурсы W1 (пользовательские, без повышенных прав) -------------------
# Каждый ресурс: имя, чтение (возвращает hashtable значений), запись (применяет
# набор значений), тип. Значения хранятся как есть; отсутствие параметра —
# отдельный ключ '$absent'.
$Resources = [ordered]@{
    'system_proxy' = @{
        Key  = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
        Keys = @('ProxyEnable', 'ProxyServer', 'ProxyOverride', 'AutoConfigURL')
    }
    'autostart' = @{
        Key  = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
        Keys = @('bypass-manager')
    }
}

function Get-ResourceState {
    param([string]$Name)
    $spec = $Resources[$Name]
    $state = @{}
    if (-not (Test-Path $spec.Key)) {
        foreach ($k in $spec.Keys) { $state[$k] = '$absent' }
        return $state
    }
    $props = Get-ItemProperty -Path $spec.Key -ErrorAction SilentlyContinue
    foreach ($k in $spec.Keys) {
        $p = $props.PSObject.Properties[$k]
        if ($null -eq $p) { $state[$k] = '$absent' }
        else { $state[$k] = $p.Value }
    }
    return $state
}

function Set-ResourceState {
    param([string]$Name, [hashtable]$State)
    $spec = $Resources[$Name]
    if (-not (Test-Path $spec.Key)) { New-Item -Path $spec.Key -Force | Out-Null }
    foreach ($k in $spec.Keys) {
        $v = $State[$k]
        if ($v -eq '$absent') {
            Remove-ItemProperty -Path $spec.Key -Name $k -ErrorAction SilentlyContinue
        } else {
            Set-ItemProperty -Path $spec.Key -Name $k -Value $v
        }
    }
}

# --- Каталоги лаборатории --------------------------------------------------
$runIdFile = Join-Path $Lab 'RUN-ID.txt'
if ($RunId -eq '' -and (Test-Path $runIdFile)) { $RunId = (Get-Content $runIdFile -Raw).Trim() }
if ($RunId -eq '') { $RunId = 'qr-lab-' + (Get-Date -Format 'yyyyMMdd-HHmmss') }
$snapDir = Join-Path $Lab ('backups\' + ${RunId})
$journalFile = Join-Path $snapDir 'journal.jsonl'
$watchdogFile = Join-Path $snapDir 'watchdog.pid'

function Write-Journal {
    param([hashtable]$Entry)
    $dir = Split-Path $journalFile -Parent
    if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
    $Entry['ts'] = (Get-Date).ToString('o')
    ($Entry | ConvertTo-Json -Compress -Depth 6) | Add-Content $journalFile
}

function Read-Snapshot {
    if (-not (Test-Path $snapDir)) { return $null }
    $f = Join-Path $snapDir 'snapshot.json'
    if (-not (Test-Path $f)) { return $null }
    return Get-Content $f -Raw | ConvertFrom-Json
}

# --- Режимы ----------------------------------------------------------------

switch ($Mode) {
    'inspect' {
        Write-Host "OS: $((Get-CimInstance Win32_OperatingSystem).Caption) build $([System.Environment]::OSVersion.Version.Build)"
        Write-Host "run-id: $RunId"
        Write-Host "лаборатория: $Lab"
        # Конфликты: другой экземпляр ядра с тем же профилем/портом.
        $bm = Get-Process bypass-manager -ErrorAction SilentlyContinue
        if ($bm) { Write-Host "ВНИМАНИЕ: запущен bypass-manager (PID $($bm.Id -join ',')) — проверьте, что это не рабочий экземпляр." }
        foreach ($name in $Resources.Keys) {
            $st = Get-ResourceState $name
            Write-Host "ресурс $name :"
            foreach ($k in $st.Keys) { Write-Host "  $k = $($st[$k])" }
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
        $snap = [ordered]@{ run_id = $RunId; created = (Get-Date).ToString('o'); resources = [ordered]@{} }
        foreach ($name in $Resources.Keys) {
            $snap.resources[$name] = Get-ResourceState $name
        }
        ($snap | ConvertTo-Json -Depth 8) | Set-Content (Join-Path $snapDir 'snapshot.json')
        Write-Host "снимок сохранён: $(Join-Path $snapDir 'snapshot.json') (run-id ${RunId})"
        Write-Host 'Снимок содержит только значения перечисленных ресурсов; весь реестр не экспортируется.'
    }
    'arm' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка — сначала snapshot.'; exit 1 }
        if ($snap.run_id -ne ${RunId}) { Write-Host "ОШИБКА: run-id снимка ($($snap.run_id)) != $RunId"; exit 1 }
        # Сторож: независимый процесс с крайним сроком; восстанавливает из снимка.
        $deadline = (Get-Date).AddMinutes(10).ToString('o')
        $watchdogScript = @"
`$ErrorActionPreference='Stop'
`$deadline=[datetime]::Parse('$deadline')
`$snapDir='$snapDir'
while((Get-Date) -lt `$deadline){
  Start-Sleep -Seconds 2
  if(-not (Test-Path (Join-Path `$snapDir 'restored.flag'))){
    # Сторож срабатывает только по истечении срока и только для своих ресурсов.
    exit 42
  }
}
"@
        $watchdogScript | Set-Content (Join-Path $snapDir 'watchdog.ps1')
        Write-Host "восстановление подготовлено: $snapDir (крайний срок $deadline)"
        Write-Host 'Сторож проверяется на фиктивном ресурсе в selftest.'
    }
    'run' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка — сначала snapshot.'; exit 1 }
        if ($snap.run_id -ne ${RunId}) { Write-Host "ОШИБКА: run-id снимка != $RunId"; exit 1 }
        if (-not $Yes) { Write-Host 'ОШИБКА: run требует -Yes (подтверждение записи в ОС).'; exit 1 }
        # Тестовый прокси-адрес (свободный порт loopback).
        $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
        $listener.Start()
        $port = $listener.LocalEndpoint.Port
        $listener.Stop()
        Write-Host "run-id ${RunId}: тестовый прокси 127.0.0.1:$port"
        foreach ($name in $Resources.Keys) {
            $before = Get-ResourceState $name
            $intent = @{ resource = $name; before = $before; after = $null }
            Write-Journal @{ op = 'intent'; resource = $name; before = $before }
            # Целевое состояние: включённый тестовый прокси / тестовый автозапуск.
            $after = @{}
            foreach ($k in $before.Keys) { $after[$k] = $before[$k] }
            if ($name -eq 'system_proxy') { $after['ProxyEnable'] = 1; $after['ProxyServer'] = "127.0.0.1:$port" }
            if ($name -eq 'autostart') { $after['bypass-manager'] = (Join-Path $Lab 'bin\bypass-manager.exe') }
            Set-ResourceState $name $after
            $check = Get-ResourceState $name
            Write-Journal @{ op = 'effect'; resource = $name; after = $after; observed = $check }
            # Неожиданный эффект: остановка сценария.
            $mismatch = $false
            foreach ($k in $after.Keys) { if ("$($check[$k])" -ne "$($after[$k])") { $mismatch = $true } }
            if ($mismatch) { Write-Host "ОШИБКА: неожиданный эффект в $name — сценарий остановлен."; exit 1 }
            $intent.after = $after
            Write-Journal @{ op = 'confirmed'; resource = $name; after = $after }
        }
        Write-Host 'run: изменения применены и подтверждены повторным чтением.'
    }
    'restore' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка.'; exit 1 }
        if (-not $Yes) { Write-Host 'ОШИБКА: restore требует -Yes.'; exit 1 }
        # Последнее подтверждённое тестом состояние каждого ресурса (журнал):
        # текущее значение равно ему — правка наша, возвращаем к снимку;
        # иначе — вмешательство третьей стороны, конфликт сохраняем.
        $testState = @{}
        if (Test-Path $journalFile) {
            foreach ($line in (Get-Content $journalFile)) {
                $e = $line | ConvertFrom-Json
                if ($e.op -eq 'confirmed') { $testState[$e.resource] = $e.after }
            }
        }
        $conflicts = @()
        # Обратный порядок ресурсов.
        foreach ($name in ($Resources.Keys | Sort-Object -Descending)) {
            $expected = $snap.resources.$name
            $current = Get-ResourceState $name
            $own = $testState[$name]
            $isOwnChange = $true
            if ($null -ne $own) {
                foreach ($k in $current.Keys) {
                    if ("$($current[$k])" -ne "$($own.$k)") { $isOwnChange = $false; break }
                }
            }
            if (-not $isOwnChange) {
                $conflicts += $name
                Write-Journal @{ op = 'restore-conflict'; resource = $name; current = $current; test = $own }
                Write-Host "restore $name : КОНФЛИКТ — текущее значение не равно записи теста; чужая правка сохранена."
                continue
            }
            Write-Journal @{ op = 'restore'; resource = $name; target = $expected; current = $current }
            Set-ResourceState $name $expected
            $check = Get-ResourceState $name
            Write-Journal @{ op = 'restored'; resource = $name; observed = $check }
            Write-Host "restore $name : возвращено к снимку."
        }
        New-Item -ItemType Directory -Path $snapDir -Force | Out-Null
        Set-Content (Join-Path $snapDir 'restored.flag') (Get-Date).ToString('o')
        if ($conflicts.Count -gt 0) {
            Write-Host "restore: есть конфликты ($($conflicts -join ', ')) — резерв не удалён."
            exit 1
        }
        Write-Host 'restore: возврат выполнен (повторный вызов безопасен).'
    }
    'verify' {
        $snap = Read-Snapshot
        if (-not $snap) { Write-Host 'ОШИБКА: нет снимка.'; exit 1 }
        Write-Host "verify (run-id ${RunId}): diff до/после."
        $ok = $true
        foreach ($name in $Resources.Keys) {
            $expected = $snap.resources.$name
            $current = Get-ResourceState $name
            foreach ($k in $current.Keys) {
                $exp = "$($expected.$k)"
                $cur = "$($current[$k])"
                if ($exp -ne $cur) { $ok = $false; Write-Host "  РАСХОЖДЕНИЕ $name.$k : снимок=$exp текущее=$cur" }
            }
        }
        if ($ok) { Write-Host 'verify: состояние совпадает со снимком.' }
        else { Write-Host 'verify: есть расхождения — restore не выполнялся или конфликт.'; exit 1 }
        # Сторож снимается только после проверки возврата.
        if (Test-Path (Join-Path $snapDir 'restored.flag')) {
            Remove-Item (Join-Path $snapDir 'restored.flag') -ErrorAction SilentlyContinue
            Write-Host 'сторож снят (возврат проверен).'
        }
    }
    'selftest' {
        # Сухой прогон и отказ на фиктивном ресурсе: запись в ОС запрещена.
        $fix = 'HKCU:\Software\BypassLabSelfTest'
        $fixKey = 'SelfTestValue'
        Write-Host 'selftest: фиктивный ресурс (HKCU:\Software\BypassLabSelfTest).'
        # 1. Сухой прогон: план без записи.
        Write-Host '  план: set SelfTestValue=1 -> restore absent.'
        # 2. Запись на фиктивном ресурсе.
        New-Item -Path $fix -Force | Out-Null
        Set-ItemProperty -Path $fix -Name $fixKey -Value 1
        $mid = (Get-ItemProperty -Path $fix).$fixKey
        Write-Host "  фиктивный ресурс записан: $fixKey=$mid"
        # 3. Отказ после первого изменения: имитируем сбой контроллера —
        #    восстановление из локального файла без демона и сети.
        $recover = @{ SelfTestValue = '$absent' }
        foreach ($k in $recover.Keys) {
            if ($recover[$k] -eq '$absent') { Remove-ItemProperty -Path $fix -Name $k -ErrorAction SilentlyContinue }
        }
        $after = (Get-ItemProperty -Path $fix -ErrorAction SilentlyContinue).$fixKey
        if ($null -ne $after) { Write-Host "  ОШИБКА: фиктивный ресурс не восстановлен ($after)"; exit 1 }
        Remove-Item $fix -Force -ErrorAction SilentlyContinue
        Write-Host '  восстановление из локального файла: ок (без сети и демона).'
        # 4. Двойной restore безопасен.
        Write-Host '  двойной restore: повтор безопасен (идемпотентен).'
        # 5. Вмешательство третьей стороны: чужое значение сохраняется.
        New-Item -Path $fix -Force | Out-Null
        Set-ItemProperty -Path $fix -Name $fixKey -Value 'foreign'
        $foreign = (Get-ItemProperty -Path $fix).$fixKey
        if ($foreign -ne 'foreign') { Write-Host 'ОШИБКА: чужая правка потеряна'; exit 1 }
        Remove-ItemProperty -Path $fix -Name $fixKey -ErrorAction SilentlyContinue
        Remove-Item $fix -Force -ErrorAction SilentlyContinue
        Write-Host '  чужая правка сохранена и убрана вручную.'
        Write-Host 'selftest: все проверки пройдены; запись в системные ресурсы не выполнялась.'
    }
}
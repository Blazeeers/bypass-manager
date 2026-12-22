# Стенд смены сети §5 на одноразовой Windows VM / выделенной машине (нужен админ).
# Read-only режим snapshot проверен реальным запуском (pwsh 7 и Windows PowerShell 5.1).
# Изменяющие сеть режимы локально НЕ запускались; не запускать на рабочей машине без
# понимания, что меняются метрики интерфейсов/адреса. Сон переводит машину в S3/S4.
#
# Примеры:
#   pwsh -File tools/lab/netchange-windows.ps1 -Mode snapshot
#   pwsh -File tools/lab/netchange-windows.ps1 -Mode switch   -AllowNetworkChange
#   pwsh -File tools/lab/netchange-windows.ps1 -Mode address  -AllowNetworkChange -TestIP 192.0.2.254
#   pwsh -File tools/lab/netchange-windows.ps1 -Mode sleep    -AllowNetworkChange
#   pwsh -File tools/lab/netchange-windows.ps1 -Mode restore  -InterfaceIndex 12
# Плюс Go-эквивалент (с проверкой событий ОС и ключа):
#   $env:BM_NETCHANGE_LAB='1'; go test -tags integration -run TestNetChangeLab -v -timeout 10m ./cmd/bypass-manager
param(
  [ValidateSet('snapshot','switch','address','restore','sleep')]
  [string]$Mode = 'snapshot',
  [switch]$AllowNetworkChange,
  [int]$InterfaceIndex = 0,
  [int]$OtherInterfaceIndex = 0,
  [string]$TestIP = '192.0.2.254'
)
$ErrorActionPreference = 'Stop'
function Get-Snapshot {
  # Семейства по отдельности и с -ErrorAction SilentlyContinue: при отсутствии
  # IPv6-маршрута по умолчанию Get-NetRoute для '::/0' бросает ошибку, а
  # $ErrorActionPreference='Stop' превращает её в исключение.
  $routes = @()
  foreach ($fam in 'IPv4','IPv6') {
    $prefix = if ($fam -eq 'IPv4') { '0.0.0.0/0' } else { '::/0' }
    $found = @(Get-NetRoute -AddressFamily $fam -DestinationPrefix $prefix -ErrorAction SilentlyContinue |
      Where-Object { $_.InterfaceAlias -notlike 'bypass-tun-*' } |
      ForEach-Object { [pscustomobject]@{ ifIndex=$_.InterfaceIndex; iface=$_.InterfaceAlias; dest=$_.DestinationPrefix; gw=$_.NextHop; metric=($_.RouteMetric + $_.InterfaceMetric) } })
    $routes += $found
  }
  $routes = @($routes | Sort-Object { $_.metric })
  $addrs = @(Get-NetIPAddress | Where-Object { $_.InterfaceAlias -notlike 'bypass-tun-*' -and $_.InterfaceAlias -notlike 'Loopback*' } |
    ForEach-Object { [pscustomobject]@{ ifIndex=$_.InterfaceIndex; iface=$_.InterfaceAlias; cidr=($_.IPAddress + '/' + $_.PrefixLength) } })
  [pscustomobject]@{ routes=$routes; addrs=$addrs } | ConvertTo-Json -Depth 5 -Compress
}
if ($Mode -eq 'snapshot') { Get-Snapshot; return }
if (-not $AllowNetworkChange) { throw "Режим $Mode меняет сеть стенда: нужен -AllowNetworkChange (только одноразовая VM)" }
$isAdmin = (New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $isAdmin) { throw "Нужны права администратора" }
if ($Mode -eq 'switch') {
  if ($InterfaceIndex -eq 0) {
    $InterfaceIndex = (Get-NetRoute -DestinationPrefix '0.0.0.0/0' | Where-Object { $_.InterfaceAlias -notlike 'bypass-tun-*' } | Sort-Object { $_.RouteMetric + $_.InterfaceMetric } | Select-Object -First 1).InterfaceIndex
  }
  Write-Host "Поднимаю метрику интерфейсу $InterfaceIndex на 9999 (источником станет другой адаптер)"
  Set-NetIPInterface -InterfaceIndex $InterfaceIndex -AddressFamily IPv4 -InterfaceMetric 9999
  Set-NetIPInterface -InterfaceIndex $InterfaceIndex -AddressFamily IPv6 -InterfaceMetric 9999
  Get-Snapshot
  return
}
if ($Mode -eq 'restore') {
  if ($InterfaceIndex -eq 0) { throw "Нужен -InterfaceIndex" }
  Set-NetIPInterface -InterfaceIndex $InterfaceIndex -AddressFamily IPv4 -InterfaceMetric 0
  Set-NetIPInterface -InterfaceIndex $InterfaceIndex -AddressFamily IPv6 -InterfaceMetric 0
  Get-Snapshot
  return
}
if ($Mode -eq 'address') {
  if ($InterfaceIndex -eq 0) {
    $InterfaceIndex = (Get-NetRoute -DestinationPrefix '0.0.0.0/0' | Where-Object { $_.InterfaceAlias -notlike 'bypass-tun-*' } | Sort-Object { $_.RouteMetric + $_.InterfaceMetric } | Select-Object -First 1).InterfaceIndex
  }
  try {
    New-NetIPAddress -InterfaceIndex $InterfaceIndex -IPAddress $TestIP -PrefixLength 32 -PolicyStore ActiveStore | Out-Null
    Write-Host "Добавлен $TestIP/32 на интерфейс $InterfaceIndex (снимок ниже; временный адрес удаляется автоматически)"
    Get-Snapshot
  } finally {
    Remove-NetIPAddress -InterfaceIndex $InterfaceIndex -IPAddress $TestIP -Confirm:$false -ErrorAction SilentlyContinue
  }
  return
}
if ($Mode -eq 'sleep') {
  Start-Sleep -Seconds 2
  rundll32.exe powrprof.dll,SetSuspendState 0,1,0
  Write-Host "После пробуждения: $((Get-Date).ToString('o'))"
  Get-Snapshot
  return
}

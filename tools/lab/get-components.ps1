#requires -Version 5.1
[CmdletBinding()]
param([Parameter(Mandatory=$true)][string]$Destination)
$ErrorActionPreference='Stop'
$items=@(
    @{File='xray.exe';Url='https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-windows-64.zip';Hash='1262522266337b824f07beb8e1375786b437683b3890105469088f8e17e0a69d'},
    @{File='sing-box.exe';Url='https://github.com/SagerNet/sing-box/releases/download/v1.14.9/sing-box-1.14.9-windows-amd64.zip';Hash='51fe912f6b357aca1863a747e9e521603c922fdc1557eecbef5f1271186c76f1'},
    @{File='wintun.dll';Url='https://www.wintun.net/builds/wintun-0.14.1.zip';Hash='07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51'}
)
$null=New-Item -ItemType Directory -Path $Destination -Force
$work=Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString('N'))
$null=New-Item -ItemType Directory -Path $work
try {
    foreach ($item in $items) {
        $dst=Join-Path $Destination $item.File
        if (Test-Path -LiteralPath $dst) { throw "File already exists: $dst" }
        $zip=Join-Path $work ($item.File+'.zip')
        Invoke-WebRequest -UseBasicParsing -Uri $item.Url -OutFile $zip
        if ((Get-FileHash $zip -Algorithm SHA256).Hash -ne $item.Hash) { throw "Archive digest mismatch: $zip" }
        $temp=Join-Path $work $item.File
        Expand-Archive -LiteralPath $zip -DestinationPath $temp
        if ($item.File -eq 'wintun.dll') {
            $source=Join-Path $temp 'wintun/bin/amd64/wintun.dll'
            if ((Get-AuthenticodeSignature -FilePath $source).Status -ne 'Valid') { throw 'Wintun signature mismatch' }
            Copy-Item (Join-Path $temp 'wintun/LICENSE.txt') (Join-Path $Destination 'wintun.LICENSE.txt')
        } else {
            $found=@(Get-ChildItem -Recurse -File -Path $temp -Filter $item.File)
            if ($found.Count -ne 1) { throw 'Unexpected release structure' }
            $source=$found[0].FullName
        }
        Copy-Item -LiteralPath $source -Destination $dst
        Get-FileHash $dst -Algorithm SHA256
    }
} finally { Remove-Item -LiteralPath $work -Recurse -Force }

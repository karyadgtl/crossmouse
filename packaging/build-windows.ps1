$ErrorActionPreference = "Stop"
$root = Split-Path (Split-Path $MyInvocation.MyCommand.Path -Parent) -Parent
Set-Location $root

$go = if ($env:GO) { $env:GO } else { "go" }
New-Item -ItemType Directory -Force -Path (Join-Path $root "dist") | Out-Null
$env:CGO_ENABLED = "0"
& $go build -trimpath -ldflags="-s -w" -o (Join-Path $root "dist\crossmouse.exe") ".\cmd\crossmouse"
if ($LASTEXITCODE -ne 0) { throw "go build failed" }

Write-Host "Built: dist\crossmouse.exe"

$ErrorActionPreference = "Stop"
$root = Split-Path (Split-Path $MyInvocation.MyCommand.Path -Parent) -Parent
Set-Location $root

$go = if ($env:GO) { $env:GO } else { "go" }
$env:CGO_ENABLED = "0"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("crossmouse-smoke-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmp | Out-Null
$exe = Join-Path $tmp "crossmouse.exe"
$config = Join-Path $tmp "config.json"

try {
    & $go build -o $exe ".\cmd\crossmouse"
    if ($LASTEXITCODE -ne 0) { throw "go build failed" }

    & $exe --version
    if ($LASTEXITCODE -ne 0) { throw "crossmouse --version failed" }

    & $exe --config $config --init
    if ($LASTEXITCODE -ne 0) { throw "crossmouse --init failed" }

    & $exe --config $config --check
    if ($LASTEXITCODE -ne 0) { throw "crossmouse --check failed" }

    & $exe --config $config --print-layout | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "crossmouse --print-layout failed" }

    & (Join-Path $root "packaging/smoke-autostart.ps1")
    if ($LASTEXITCODE -ne 0) { throw "autostart smoke failed" }

    Write-Host "WINDOWS_SMOKE_OK"
}
finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

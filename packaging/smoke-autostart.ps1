$ErrorActionPreference = "Stop"
$root = Split-Path (Split-Path $MyInvocation.MyCommand.Path -Parent) -Parent
$packaging = Join-Path $root "packaging"
$scripts = Get-ChildItem -Path $packaging -Filter "*.ps1" -File

foreach ($script in $scripts) {
    $tokens = $null
    $errors = $null
    [void][System.Management.Automation.Language.Parser]::ParseFile($script.FullName, [ref]$tokens, [ref]$errors)
    if ($errors.Count -gt 0) {
        throw "PowerShell syntax errors in $($script.Name): $($errors[0].Message)"
    }
}

$checks = @(
    @{ File = "register-startup.ps1"; Needle = "Programs\Startup" },
    @{ File = "register-startup.ps1"; Needle = "config.example.json" },
    @{ File = "unregister-startup.ps1"; Needle = "CrossMouse.lnk" },
    @{ File = "install-windows.ps1"; Needle = "Autostart" },
    @{ File = "smoke-windows.ps1"; Needle = "smoke-autostart.ps1" }
)

foreach ($check in $checks) {
    $path = Join-Path $packaging $check.File
    $content = Get-Content -Path $path -Raw
    if ($content -notmatch [regex]::Escape($check.Needle)) {
        throw "$($check.File) is missing $($check.Needle)"
    }
}

if (-not (Test-Path (Join-Path $root "config.example.json"))) {
    throw "config.example.json is missing"
}

Write-Host "AUTOSTART_SMOKE_OK"

param([switch]$Autostart)

$ErrorActionPreference = "Stop"
$root = Split-Path (Split-Path $MyInvocation.MyCommand.Path -Parent) -Parent
$exe = Join-Path $root "dist\crossmouse.exe"

if (-not (Test-Path $exe)) {
    throw "Build first: dist\crossmouse.exe not found"
}

$installDir = Join-Path $env:LOCALAPPDATA "Programs\CrossMouse"
New-Item -ItemType Directory -Force -Path $installDir | Out-Null
Copy-Item -Path $exe -Destination (Join-Path $installDir "crossmouse.exe") -Force

$shortcutPath = Join-Path $env:APPDATA "Microsoft\Windows\Start Menu\Programs\CrossMouse.lnk"
$shell = New-Object -ComObject WScript.Shell
$shortcut = $shell.CreateShortcut($shortcutPath)
$shortcut.TargetPath = Join-Path $installDir "crossmouse.exe"
$shortcut.WorkingDirectory = $installDir
$shortcut.Description = "CrossMouse - share one mouse and keyboard over LAN"
$shortcut.Save()

$configDir = Join-Path $env:APPDATA "crossmouse"
$configPath = Join-Path $configDir "config.json"
New-Item -ItemType Directory -Force -Path $configDir | Out-Null
if (-not (Test-Path $configPath)) {
    Copy-Item -Path (Join-Path $root "config.example.json") -Destination $configPath
}

Write-Host "Installed: $installDir\crossmouse.exe"
Write-Host "Start Menu: $shortcutPath"
Write-Host "Default config: $configPath"

if ($Autostart) {
    & (Join-Path $root "packaging/register-startup.ps1")
}

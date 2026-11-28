param([switch]$Force)

$ErrorActionPreference = "Stop"
$root = Split-Path (Split-Path $MyInvocation.MyCommand.Path -Parent) -Parent
$installed = Join-Path $env:LOCALAPPDATA "Programs\CrossMouse\crossmouse.exe"
$built = Join-Path $root "dist\crossmouse.exe"
$exe = if (Test-Path $installed) { $installed } elseif (Test-Path $built) { $built } else { throw "Build first or run install-windows.ps1" }

$configDir = Join-Path $env:APPDATA "crossmouse"
$configPath = Join-Path $configDir "config.json"
$example = Join-Path $root "config.example.json"
New-Item -ItemType Directory -Force -Path $configDir | Out-Null
if ($Force -or -not (Test-Path $configPath)) {
    Copy-Item -Path $example -Destination $configPath -Force
}

$startupDir = Join-Path $env:APPDATA "Microsoft\Windows\Start Menu\Programs\Startup"
New-Item -ItemType Directory -Force -Path $startupDir | Out-Null
$shortcutPath = Join-Path $startupDir "CrossMouse.lnk"
$shell = New-Object -ComObject WScript.Shell
$shortcut = $shell.CreateShortcut($shortcutPath)
$shortcut.TargetPath = $exe
$shortcut.WorkingDirectory = Split-Path $exe -Parent
$shortcut.Arguments = '--config "' + $configPath + '"'
$shortcut.Description = "CrossMouse - share one mouse and keyboard over LAN"
$shortcut.Save()

Write-Host "Registered startup shortcut: $shortcutPath"
Write-Host "Default config: $configPath"

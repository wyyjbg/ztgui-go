# 起界面（把运行产物关在包内的 run\ 里，别把源码目录弄脏）。
# 用法： powershell -File scripts\run.ps1 [-Gui] [-Once] [-Args "..."]
param(
  [switch]$Gui,      # 用无窗口版 ztgui-gui.exe
  [switch]$Once,     # 无界面跑一轮（出 41 列 CSV）
  [string]$Args = '' # 额外开关，原样透传，例："--date 20261127 --min-chg 3"
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$bin = Join-Path $root 'goapp\bin'
$run = Join-Path $root 'run'
New-Item -ItemType Directory -Force $run | Out-Null

$exe = Join-Path $bin $(if ($Gui) { 'ztgui-gui.exe' } else { 'ztgui.exe' })
if (-not (Test-Path $exe)) { throw "没找到 $exe —— 先跑 scripts\build.ps1" }

$full = @('--dir', $run)
if ($Once) { $full += @('--once', '--csv', (Join-Path $run "zt_$(Get-Date -Format yyyyMMdd_HHmmss).csv")) }
if ($Args) { $full += ($Args -split '\s+') }

Write-Host "运行：$exe $($full -join ' ')"
& $exe @full

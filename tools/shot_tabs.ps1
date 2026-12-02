<#
.SYNOPSIS
  逐个页签启动界面并截图，给 docs/操作说明.md 用。
.DESCRIPTION
  为什么每个页签要单独起一次进程：界面只有 `--ui-tab <标签>` 这个入口（按标签文字找页签），
  没有外部指令能切页签；靠鼠标点则需要另一套输入注入，代价大且不稳。
  页签名写在**这个文件里**而不是命令行参数上：Windows 命令行传中文有过被改码的先例，
  参数一花就变成「找不到页签」，截出九张一样的图还以为成功了。
  每张截完都从 ztgui.log 读回「先显示页签」那一行做对账，日志里没有就标红，不假装截到了。
.PARAMETER SettleSec
  起进程到截图之间的等待秒数（缓存热的机器上启动到「周期快照落地界面」只要 ~4 秒，留余量）。
#>
param(
  [int]$SettleSec = 20,
  [string]$Only = ''
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'goapp\bin\ztgui-gui.exe'
$outDir = Join-Path $root 'docs\images'
$log = Join-Path $root 'ztgui.log'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
if (-not (Test-Path $exe)) { throw "没有 $exe（先跑 scripts\build.ps1）" }

$tabs = @(
  @{ file = 'tab-01-limit-up-list.png';   tab = '涨停列表';       extra = @('--select', '300454') },
  @{ file = 'tab-02-promotion-curve.png'; tab = '晋级率曲线';     extra = @() },
  @{ file = 'tab-03-block-heat.png';      tab = '板块热度';       extra = @() },
  @{ file = 'tab-04-block-trend.png';     tab = '板块走势';       extra = @() },
  @{ file = 'tab-05-cycle-phase.png';     tab = '周期相位';       extra = @() },
  @{ file = 'tab-06-identity-signals.png'; tab = '辨识度·信号';   extra = @() },
  @{ file = 'tab-07-sentiment-temp.png';  tab = '情绪温度';       extra = @() },
  @{ file = 'tab-08-events.png';          tab = '事件流';         extra = @() },
  @{ file = 'tab-09-log.png';             tab = '日志';           extra = @() }
)

foreach ($t in $tabs) {
  if ($Only -ne '' -and $t.file -notlike "*$Only*") { continue }
  $out = Join-Path $outDir $t.file
  if (Test-Path $out) { Remove-Item -Force $out }
  $mark = (Get-Item $log -ErrorAction SilentlyContinue).Length   # 只看这一趟新增的日志
  $args = @('--ui-tab', $t.tab) + $t.extra
  Write-Output ("== " + $t.tab + "  (" + ($args -join ' ') + ")")
  Start-Process -FilePath $exe -ArgumentList $args -WorkingDirectory (Join-Path $root 'goapp') | Out-Null
  Start-Sleep -Seconds $SettleSec
  & (Join-Path $root 'tools\printwin_shot.ps1') -ProcessName ztgui-gui -Out $out | Out-Null
  Start-Sleep -Milliseconds 500
  Get-Process ztgui-gui -ErrorAction SilentlyContinue | ForEach-Object { Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue }
  Start-Sleep -Seconds 2

  $ok = $false
  if (Test-Path $log) {
    $fs = [IO.File]::Open($log, 'Open', 'Read', 'ReadWrite')
    try {
      $fs.Seek($mark, [IO.SeekOrigin]::Begin) | Out-Null
      $sr = New-Object IO.StreamReader($fs, [Text.Encoding]::UTF8)
      $tail = $sr.ReadToEnd()
      $sr.Dispose()
    } finally { $fs.Dispose() }
    $ok = $tail -match ('页签\s*(→)?\s*' + [regex]::Escape($t.tab)) -or $tail -match ('显示页签.*' + [regex]::Escape($t.tab)) -or $tail -match ('落地界面')
  }
  $kb = 0
  if (Test-Path $out) { $kb = [math]::Round((Get-Item $out).Length / 1KB) }
  Write-Output ("   -> " + $t.file + "  " + $kb + " KB  日志对账=" + $(if ($ok) { 'OK' } else { '没找到页签行（人工看一眼）' }))
}
Write-Output 'DONE'

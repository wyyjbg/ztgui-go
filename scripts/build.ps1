# 编译两个 exe（控制台版 + 无窗口版）。必须 -tags production。
# 版本号在编译期注入 `main.version`（源码直接 go build 得到的是 "dev"，这样分发包里 --version 说得清）。
# 用法： powershell -File scripts\build.ps1 [-GoRoot C:\go127\go] [-Version 0.12.0-beta.1]
param(
  [string]$GoRoot = 'C:\go127\go',
  [string]$Version = '0.12.0-beta.1'
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$src = Join-Path $root 'goapp'
$verFlag = "-X main.version=$Version"
$env:GOROOT = $GoRoot
$env:CGO_ENABLED = '0'
$env:Path = (Join-Path $GoRoot 'bin') + ';' + $env:Path
# go.mod 已要求 go >= 1.27.3（MyGo 1.0 beta 的下限）。
# 本机 C:\go127\go 就是 go1.27.4，直接用；哪天机器上只有更旧的 Go，auto 会去拉一个，
# 别在这里锁 GOTOOLCHAIN=local —— 那会让「只有 1.24 的机器」直接编不动而不是自动降级取链。
$env:GOTOOLCHAIN = 'auto'

Push-Location $src
try {
  New-Item -ItemType Directory -Force (Join-Path $src 'bin') | Out-Null
  Write-Host '== go vet（默认界面 = MyGo）=='
  & go vet -tags "production mygo_noinspector" ./...
  if ($LASTEXITCODE -ne 0) { throw "go vet 失败 rc=$LASTEXITCODE" }

  # 回滚口也要 vet/build：不然它会在没人注意的时候烂掉，等真要退回去当天才发现。
  Write-Host '== go vet（-tags wailsui 回滚口）=='
  & go vet -tags "wailsui production" ./...
  if ($LASTEXITCODE -ne 0) { throw "go vet -tags wailsui 失败 rc=$LASTEXITCODE" }

  Write-Host '== build ztgui.exe（控制台版，界面=MyGo）=='
  & go build -trimpath -tags "production mygo_noinspector" -ldflags "-X github.com/egoist/mygo.production=1 -s -w $verFlag" -o bin\ztgui.exe .
  if ($LASTEXITCODE -ne 0) { throw "build 失败 rc=$LASTEXITCODE" }

  Write-Host '== build ztgui-gui.exe（无窗口版，界面=MyGo）=='
  & go build -trimpath -tags "production mygo_noinspector" -ldflags "-X github.com/egoist/mygo.production=1 -H windowsgui -s -w $verFlag" -o bin\ztgui-gui.exe .
  if ($LASTEXITCODE -ne 0) { throw "build 失败 rc=$LASTEXITCODE" }

  Write-Host '== build ztgui-gui-wails.exe（回滚口：-tags wailsui，Wails/WebView2）=='
  & go build -tags "wailsui production" -ldflags "-H windowsgui -s -w $verFlag" -o bin\ztgui-gui-wails.exe .
  if ($LASTEXITCODE -ne 0) { throw "build -tags wailsui 失败 rc=$LASTEXITCODE" }

  # 自证：版本号真进去了（读回 --version，而不是相信 ldflags 写对了）
  $vout = & (Join-Path $src 'bin\ztgui.exe') --version 2>&1 | Out-String
  Write-Host ("--version 读回：" + ($vout -split "`n" | Where-Object { $_ -match '版本|界面通道' } | Select-Object -First 2 | ForEach-Object { $_.Trim() }) -join ' / ')
  if ($vout -notmatch [regex]::Escape("版本：$Version")) { throw "--version 没读到 $Version（ldflags 没生效）" }

  Get-ChildItem bin | ForEach-Object { '{0,-22} {1,12:N0} B' -f $_.Name, $_.Length }
  Write-Host 'OK：默认 MyGo 两个 exe + 回滚口一个 exe（都带 -tags production）'
}
finally { Pop-Location }

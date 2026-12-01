# 全量自检（离线）：go vet（默认口 + 回滚口）+ go test 全包（含基线名单自证）+ 前端三套。
# 用法： powershell -File scripts\test.ps1 [-GoRoot C:\go127\go] [-Node <node.exe>] [-Net] [-Baseline <名单>] [-StrictFrontend]
#   -Net       打开 TDX_NET=1，让那几个联网探针用例也跑（要能出网）。
#   -Baseline  已知失败名单（默认 goapp\debug\baseline_fails.txt）。给了就按「失败名单不许扩大」判：
#              只有基线之外**新增**的失败才算失败。为什么要有这个开关：分发包里
#              goapp\testdata\golden\ 是空目录，那 21 个只读夹具的用例在干净机器上必然 fail
#              （详见 README §6.1），不该把「换了台机器」当成「改坏了代码」。
#              名单自己也会被体检：躺着已不存在的测试名会被点名（防止基线腐烂）。
#   -StrictFrontend  前端 present_parity 一有差异就当回归拦下来（默认只警告，
#              因为 §17.6 登记过 `sem=heat` 这类已知差异）。
param(
  [string]$GoRoot = 'C:\go127\go',
  [string]$Node = '',
  [string]$Baseline = '',
  [switch]$Net,
  [switch]$StrictFrontend
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$src = Join-Path $root 'goapp'
$env:GOROOT = $GoRoot
$env:CGO_ENABLED = '0'
$env:Path = (Join-Path $GoRoot 'bin') + ';' + $env:Path
# go.mod 已要求 go >= 1.27.3；本机 C:\go127\go 是 go1.27.4。更旧的机器让 auto 去取工具链。
$env:GOTOOLCHAIN = 'auto'
if ($Net) { $env:TDX_NET = '1' }
# 相对路径要在 Push-Location 之前解析成绝对路径：脚本内部会切到 goapp 再往下跑，
# 那时 -Baseline goapp\debug\... 会被当成 goapp\goapp\debug\... 而 Test-Path 失败，
# 于是「有基线却判成没给基线」（上一版的坑，2026-11-30 实测踩到）。
if ($Baseline -and -not [System.IO.Path]::IsPathRooted($Baseline)) {
  $Baseline = Join-Path (Get-Location).Path $Baseline
}

Push-Location $src
try {
  Write-Host '== gofmt（应为空）=='
  $bad = & gofmt -l .
  if ($bad) { Write-Host "未格式化：`n$bad" }

  Write-Host '== go vet -tags production ./... =='
  & go vet -tags production ./...
  if ($LASTEXITCODE -ne 0) { throw "go vet 失败 rc=$LASTEXITCODE" }

  # 回滚口也要体检（README §5 早就这么要求，以前只有 build.ps1 里做了）。
  Write-Host '== go vet -tags "wailsui production" ./... =='
  & go vet -tags "wailsui production" ./...
  if ($LASTEXITCODE -ne 0) { throw "go vet（回滚口）失败 rc=$LASTEXITCODE" }

  Write-Host '== go test ./... -count=1 =='
  New-Item -ItemType Directory -Force (Join-Path $src 'debug') | Out-Null
  $log = Join-Path $src 'debug\gate_test.log'
  & go test ./... -count=1 *> $log
  $rc = $LASTEXITCODE
  Get-Content $log | Select-String -Pattern '^(ok|FAIL|---|\?\?)' | Select-Object -First 30
  $fails = @(Select-String -Path $log -Pattern '^--- FAIL: (\S+)' | ForEach-Object { $_.Matches[0].Groups[1].Value } | Sort-Object -Unique)
  $fails | Set-Content -Encoding UTF8 (Join-Path $src 'debug\gate_fails.txt')
  if (-not $Baseline) { $Baseline = Join-Path $src 'debug\baseline_fails.txt' }
  if ($rc -ne 0) {
    if ($Baseline -and (Test-Path $Baseline)) {
      $known = @(Get-Content $Baseline | Where-Object { $_ -ne '' })
      $new = @($fails | Where-Object { $known -notcontains $_ })
      Write-Host "失败 $($fails.Count) 个（基线名单 $($known.Count) 个）"
      if ($new.Count -gt 0) { throw ("新增失败（回归）：`n" + ($new -join "`n")) }
      # 基线本身也要体检：判据是「失败名单不许超出基线」，那基线里若躺着已经不存在的测试名，
      # 名单就只会越拖越长、谁也发现不了（2026-12-01 盘点：25 条里 4 条是陈旧名）。
      $listLog = Join-Path $src 'debug\gate_list.log'
      & go test -tags production -list '.*' ./... *> $listLog
      $have = @{}
      Get-Content $listLog | ForEach-Object { if ($_ -match '^(Test\w*)$') { $have[$matches[1]] = $true } }
      $ghost = @($known | Where-Object { -not $have[$_] })
      if ($ghost.Count -gt 0) {
        Write-Host "基线里有 $($ghost.Count) 个已不存在的测试名（陈旧条目，请从 baseline_fails.txt 删掉）：$($ghost -join ', ')"
      }
      Write-Host '失败名单没有超出基线 —— 都是 testdata\golden 缺夹具那批，见 README §6.1'
    } else {
      throw "go test 失败 rc=$rc，且没给可比的 -Baseline，判不了是不是回归"
    }
  }

  if (-not $Node) {
    $cand = Get-Command node -ErrorAction SilentlyContinue
    if ($cand) { $Node = $cand.Source }
  }
  if ($Node -and (Test-Path $Node)) {
    Write-Host '== 前端自检：canvas 绘制 =='
    & $Node frontend\assets\charts_test.mjs
    if ($LASTEXITCODE -ne 0) { throw 'charts_test 失败' }
    Write-Host '== 前端自检：接线（必须 cwd=goapp）=='
    & $Node tools_test\frontend_check.mjs
    if ($LASTEXITCODE -ne 0) { throw 'frontend_check 失败' }
    # 第三套：present 的 JS 兜底副本 vs Go 绑定（46 条，逐字符串）。
    # 以前它只活在 README 的一句话里，脚本没挂 ⇒ 本机又没 node ⇒ 三套全没跑过。
    # 现在挂上，但**先只警告不拦门**：§17.6 登记过 `sem=heat` 这类已知差异，
    # 装 node 当天不该把它们当回归炸出来。要拦就加 -StrictFrontend。
    Write-Host '== 前端自检：present 口径 vs JS 副本 =='
    Push-Location $src
    & $Node tools_test\present_parity.mjs
    $parityRc = $LASTEXITCODE
    Pop-Location
    if ($parityRc -ne 0) {
      if ($StrictFrontend) { throw "present_parity 失败 rc=$parityRc" }
      Write-Host "警告：present_parity rc=$parityRc（已知差异登记见 docs/GO_迁移结果.md §17.6；要按回归拦就加 -StrictFrontend）"
    }
  } else {
    Write-Host '（没找到 node，跳过前端三套自检：charts_test / frontend_check / present_parity）'
  }
  Write-Host 'OK'
}
finally { Pop-Location }

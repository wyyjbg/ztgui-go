# ---------------------------------------------------------------------------
# package.ps1 —— 打**二进制**分发包：Windows x86_64 与 macOS（arm64 + x86_64）
#
#   powershell -ExecutionPolicy Bypass -File scripts\package.ps1
#   可选：-GoRoot C:\go127\go  -OutDir dist  -Stamp 20261201  -Version 0.12.0-beta.1  -SkipWails  -WindowsArm64
#
# 三条硬规矩（跟 scripts\build.ps1 一致）：
#   1. 必须 -tags production，否则编出来的东西判定口径不对；
#   2. CGO_ENABLED=0 + -mod=vendor：全程离线、不依赖 C 工具链；
#      macOS 那两个二进制就靠这条才能从 Windows 交叉编译（MyGo 的 darwin 后端走 Metal + purego）。
#   3. 打完必须自证：逐个文件验魔数/架构 + go version -m 读回模块与标签，
#      否则"编译成功"这四个字不值钱（交叉编译最常见的坑是拿错 GOOS 缓存假装成功）。
# ---------------------------------------------------------------------------
param(
  [string]$GoRoot = 'C:\go127\go',
  [string]$OutDir = 'dist',
  [string]$Stamp  = (Get-Date -Format 'yyyyMMdd'),
  [string]$Version = '0.12.0-beta.1',
  [switch]$SkipWails,
  [switch]$WindowsArm64
)

$ErrorActionPreference = 'Stop'
$env:GOROOT = $GoRoot
$env:PATH = "$GoRoot\bin;$env:PATH"
$env:CGO_ENABLED = '0'
$env:GOFLAGS = '-mod=vendor'

$repo = (Resolve-Path "$PSScriptRoot\..").Path
$src  = Join-Path $repo 'goapp'
Set-Location $src

function Build([string]$goos, [string]$goarch, [string]$out, [string]$tags, [string]$ldflags) {
  $env:GOOS = $goos; $env:GOARCH = $goarch
  if ($tags -eq 'production') {
    $tags = 'production mygo_noinspector'
    $ldflags += ' -X github.com/egoist/mygo.production=1'
  }
  $args = @('build', '-trimpath', '-tags', $tags)
  # 版本号编译期注入 main.version：源码直接 go build 得到 "dev"，分发包必须是发布号，
  # 否则用户在 Mac 上跑 --version 只会看到 "dev"，出问题对不上是哪一版。
  $ld = (@($ldflags, "-X main.version=$Version") | Where-Object { $_ }) -join ' '
  if ($ld) { $args += @('-ldflags', $ld) }
  $args += @('-o', $out, '.')
  Write-Host ("  go " + ($args -join ' '))
  & go @args
  $rc = $LASTEXITCODE
  $env:GOOS = ''; $env:GOARCH = ''
  if ($rc -ne 0) { throw "编译失败：$out（GOOS=$goos GOARCH=$goarch，rc=$rc）" }
}

$stage = Join-Path (Join-Path $repo $OutDir) "stage-$Stamp"
if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }

$winDir  = Join-Path $stage 'ztgui-windows-x86_64'
$macDir  = Join-Path $stage 'ztgui-macos'
New-Item -ItemType Directory -Force -Path (Join-Path $winDir 'bin') | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $macDir 'bin') | Out-Null

$stripped = '-s -w'
$winGui   = "-H windowsgui $stripped"

Write-Host '== Windows x86_64 =='
Build windows amd64 (Join-Path $winDir 'bin\ztgui.exe')       'production' $stripped
Build windows amd64 (Join-Path $winDir 'bin\ztgui-gui.exe')   'production' $winGui
if (-not $SkipWails) {
  Build windows amd64 (Join-Path $winDir 'bin\ztgui-gui-wails.exe') 'wailsui production' $winGui
}

Write-Host '== macOS（交叉编译：arm64 + x86_64）=='
Build darwin arm64 (Join-Path $macDir 'bin\ztgui-arm64') 'production' $stripped
Build darwin amd64 (Join-Path $macDir 'bin\ztgui-x86_64') 'production' $stripped

if ($WindowsArm64) {
  Write-Host '== Windows ARM64 =='
  New-Item -ItemType Directory -Force -Path (Join-Path $stage 'ztgui-windows-arm64\bin') | Out-Null
  Build windows arm64 (Join-Path $stage 'ztgui-windows-arm64\bin\ztgui-gui.exe') 'production' $winGui
  Copy-Item (Join-Path $repo 'packaging\说明-windows.txt') (Join-Path $stage 'ztgui-windows-arm64\使用说明.txt')
}

# ---- 自证：版本号真进了二进制（跑 Windows 那个控制台 exe 的 --version） ----
$vx = Join-Path $winDir 'bin\ztgui.exe'
$vout = & $vx --version 2>&1 | Out-String
Write-Host ("--version 读回：" + (($vout -split "`n" | Where-Object { $_ -match '\S' } | Select-Object -First 3) -join ' / '))
if ($vout -notmatch [regex]::Escape("版本：$Version")) { throw "包里的 exe --version 没读到 v$Version（ldflags 没生效，发出去的会是 dev）" }

# ---- 启动器：run.cmd 用 CRLF（Windows），run.command 必须 LF（CRLF 会让 sh 报语法错） ----
$cmd = @"
@echo off
cd /d "%~dp0"
start "" "bin\ztgui-gui.exe" %*
"@
$launcher = Join-Path $winDir 'run.cmd'
[IO.File]::WriteAllText($launcher, ($cmd -replace "`r`n", "`n" -replace "`n", "`r`n"), (New-Object Text.UTF8Encoding $false))
if ($WindowsArm64) { Copy-Item $launcher (Join-Path $stage 'ztgui-windows-arm64\run.cmd') }

$sh = @(
  '#!/bin/sh',
  'cd "$(dirname "$0")"',
  'case "$(uname -m)" in',
  '  arm64)  exec ./bin/ztgui-arm64 "$@" ;;',
  '  *)      exec ./bin/ztgui-x86_64 "$@" ;;',
  'esac',
  ''
) -join "`n"
[IO.File]::WriteAllText((Join-Path $macDir 'run.command'), $sh, (New-Object Text.UTF8Encoding $false))

Copy-Item (Join-Path $repo 'packaging\说明-windows.txt') (Join-Path $winDir '使用说明.txt')
Copy-Item (Join-Path $repo 'packaging\说明-macos.txt')   (Join-Path $macDir '使用说明.txt')

# ---- 自证：魔数 / 架构 / 模块与标签（这一步不是装饰，交叉编译最容易在这里骗自己） ----
function MachoArch([string]$path) {
  $b = [IO.File]::ReadAllBytes($path)
  $magic = ($b[0..3] | ForEach-Object { $_.ToString('x2') }) -join ''
  # Mach-O 头：magic(4) cputype(4) cpusubtype(4) filetype(4) —— cputype 在**偏移 4**，
  # 别读到 12（那是 filetype；之前在这里读成 "cpu2"=MH_EXECUTE，等于没验架构）。
  $cputype = [BitConverter]::ToUInt32($b, 4) -band 0x000000ff
  $filetype = [BitConverter]::ToUInt32($b, 12)
  $arch = $(if ($cputype -eq 12) { 'arm64' } elseif ($cputype -eq 7) { 'x86_64' } else { "cpu$cputype" })
  $kind = $(if ($filetype -eq 2) { 'EXEC' } else { "type$filetype" })
  return @{ magic = $magic; arch = $arch; kind = $kind }
}
function PeArch([string]$path) {
  $b = [IO.File]::ReadAllBytes($path)
  $pe = [BitConverter]::ToInt32($b, 60)
  $m = [BitConverter]::ToUInt16($b, $pe + 4)
  # Subsystem 在 optional header 偏移 68（PE32+）：2=GUI（无控制台窗口），3=CUI（控制台）
  $sub = [BitConverter]::ToUInt16($b, $pe + 24 + 68)
  $archname = $(if ($m -eq 0x8664) { 'x86_64' } elseif ($m -eq 0xaa64) { 'arm64' } else { ("0x{0:x}" -f $m) })
  return "$archname subsystem=$sub" + $(if ($sub -eq 2) { '(GUI)' } elseif ($sub -eq 3) { '(CUI)' } else { '' })
}

$lines = New-Object Collections.Generic.List[string]
$lines.Add("ztgui（Go 版）二进制分发包  版本 v$Version")
$lines.Add("构建时间：$(Get-Date -Format 'yyyy-MM-dd HH:mm:ss zzz')")
$lines.Add("Go 工具链：$(go version)")
$lines.Add("编译标签：CGO_ENABLED=0  GOFLAGS=-mod=vendor  tags=production mygo_noinspector" + $(if ($SkipWails) { '' } else { '（回滚口 tags=wailsui production）' }))
# 这一句以前写死「非 git 仓库，没有提交号」——发 v0.1 之后仓库就是 git 仓库了，再写就是谎话。
# 现在读真号：短 SHA + 指到这个提交上的标签（如果有）+ 工作区是否干净。
# 现场坑：发布包是**先打 tag 再打包**的，所以标签在、工作区干净这两条同时成立才说明
# 「这包就是那个提交编出来的」；少一个就得在 Release 正文里说清楚是哪一次构建。
$gitExe = (Get-Command git -ErrorAction SilentlyContinue).Source
if (-not $gitExe) {
  foreach ($cand in @((Join-Path $env:ProgramFiles 'Git\cmd\git.exe'), (Join-Path ${env:ProgramFiles(x86)} 'Git\cmd\git.exe'))) {
    if ($cand -and (Test-Path $cand)) { $gitExe = $cand; break }
  }
}
$srcLine = "源码：https://github.com/wyyjbg/ztgui-go"
if ($gitExe) {
  $sha = ((& $gitExe -C $repo rev-parse --short HEAD 2>$null) | Out-String).Trim()
  if ($sha) {
    $onTag = ((& $gitExe -C $repo describe --tags --exact-match HEAD 2>$null) | Out-String).Trim()
    $dirty = ((& $gitExe -C $repo status --porcelain 2>$null) | Out-String).Trim()
    $srcLine += "  git $sha"
    if ($onTag) { $srcLine += "（标签 $onTag）" }
    $srcLine += $(if ($dirty) { '  工作区有未提交改动（包内容与该提交不完全一致）' } else { '  工作区干净' })
  } else {
    $srcLine += '（git 里读不出提交号）'
  }
} else {
  $srcLine += '（机器上找不到 git，提交号未记录）'
}
$lines.Add($srcLine)
$lines.Add("")
$lines.Add("== 每个文件 ==")
foreach ($f in Get-ChildItem -Recurse -File $stage | Sort-Object FullName) {
  $rel = $f.FullName.Substring($stage.Length + 1)
  $how = ''
  if ($f.Extension -eq '.exe') {
    $how = "PE $(PeArch $f.FullName)"
    $arch = if ($rel -match 'windows-arm64') { 'arm64' } else { 'x86_64' }
    $subsystem = if ($f.Name -eq 'ztgui.exe') { 3 } else { 2 }
    if ($how -notlike "PE $arch subsystem=$subsystem*") { throw "Windows 架构或子系统错误 $rel $how" }
  }
  elseif ($rel -match 'bin[\\/]ztgui-') {
    $m = MachoArch $f.FullName
    if ($m.magic -notin @('cffaedfe', 'cefaedfe')) { throw "不是 Mach-O：$rel 头=$($m.magic)（交叉编译没成）" }
    if ($m.kind -ne 'EXEC') { throw "Mach-O 不是可执行文件：$rel（$($m.kind)）" }
    $want = $(if ($rel -match 'arm64') { 'arm64' } else { 'x86_64' })
    if ($m.arch -ne $want) { throw "架构不对：$rel 实际 $($m.arch)，要 $want" }
    $how = "Mach-O $($m.arch) EXEC"
  }
  $lines.Add(("{0,-46} {1,9:N0} B  {2}" -f $rel, $f.Length, $how))
}
# 读回模块路径与构建标签：证明带的是 production，而不是误编的默认口
$lines.Add("")
$lines.Add("== go version -m（读回模块与标签，防伪证）==")
foreach ($pair in @(@{p=(Join-Path $winDir 'bin\ztgui.exe'); t='windows/amd64'}, @{p=(Join-Path $macDir 'bin\ztgui-arm64'); t='darwin/arm64'})) {
  $mod = go version -m $pair.p 2>$null | Out-String
  $tagline = ($mod -split "`n" | Where-Object { $_ -match 'mod=|tags=' } | Select-Object -First 2) -join ' '
  if ($tagline -notmatch 'mygo_noinspector' -or $tagline -notmatch 'production') { throw "正式构建标签缺失 $tagline" }
  $mygo = ($mod -split "`n" | Where-Object { $_ -match 'dep\s+github.com/egoist/mygo\s+v1\.0\.' } | Select-Object -First 1)
  if (-not $mygo) { throw "包内未检测到 MyGo 1.0 模块 $($pair.p)" }
  $lines.Add("$($pair.t): $tagline")
  $lines.Add($mygo.Trim())
}
[IO.File]::WriteAllText((Join-Path $winDir 'VERSION.txt'), ($lines -join "`r`n"), (New-Object Text.UTF8Encoding $true))
[IO.File]::WriteAllText((Join-Path $macDir 'VERSION.txt'), ($lines -join "`n"), (New-Object Text.UTF8Encoding $false))

if ($WindowsArm64) {
  Copy-Item (Join-Path $winDir 'VERSION.txt') (Join-Path $stage 'ztgui-windows-arm64\VERSION.txt')
}

# ---- 校验清单（每个子目录一份） ----
foreach ($d in Get-ChildItem -Directory $stage) {
  $sums = New-Object Collections.Generic.List[string]
  foreach ($f in Get-ChildItem -Recurse -File $d.FullName | Where-Object { $_.Name -ne 'SHA256SUMS.txt' } | Sort-Object Name) {
    $h = (Get-FileHash -Algorithm SHA256 -Path $f.FullName).Hash.ToLower()
    $rel = $f.FullName.Substring($d.FullName.Length + 1) -replace '\\', '/'
    $sums.Add("$h  $rel")
  }
  [IO.File]::WriteAllText((Join-Path $d.FullName 'SHA256SUMS.txt'), (($sums -join "`n") + "`n"), (New-Object Text.UTF8Encoding $false))
}

# ---- 压包 ----
# 两条都不能用现成 cmdlet/API：
#   * `Compress-Archive`（PS 5.1）条目名写 `bin\ztgui-arm64`；
#   * .NET Framework 的 `ZipFile.CreateFromDirectory` 也一样写反斜杠（只有 .NET Core 修了）。
# macOS 的 unzip 不认识反斜杠 ⇒ 解出来是个名字里带反斜杠的文件，整个 Mac 包是坏的。
# 所以手工建条目：名字一律 `/`，并且把 Unix 权限写进 external attributes
# （S_IFREG|0755 = 0x81a4），这样 Mac 上解出来**直接可执行，不用 chmod**。
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
function New-DistZip([string]$dir, [string]$zip, [bool]$unixExec) {
  if (Test-Path $zip) { Remove-Item -Force $zip }
  $fs = [IO.File]::Open($zip, [IO.FileMode]::Create)
  $za = New-Object IO.Compression.ZipArchive($fs, [IO.Compression.ZipArchiveMode]::Create)
  try {
    foreach ($f in Get-ChildItem -Recurse -File $dir | Sort-Object FullName) {
      $rel = $f.FullName.Substring($dir.Length + 1) -replace '\\', '/'
      $entry = $za.CreateEntry($rel, [IO.Compression.CompressionLevel]::Optimal)
      if ($unixExec -and ($rel -match '^bin/' -or $rel -eq 'run.command')) {
        # 高 16 位是 Unix st_mode：S_IFREG(0o100000=0x8000) | 0755(0x1ED)。
        # （写成 0x1a4 就成了 0644 —— 解出来没有执行位，Mac 上直接"权限不够"。）
        $entry.ExternalAttributes = 0x81ED -shl 16
      }
      $es = $entry.Open()
      try {
        $bytes = [IO.File]::ReadAllBytes($f.FullName)
        $es.Write($bytes, 0, $bytes.Length)
      } finally { $es.Dispose() }
    }
  } finally { $za.Dispose(); $fs.Dispose() }
}
$outRoot = Join-Path $repo $OutDir
New-Item -ItemType Directory -Force -Path $outRoot | Out-Null
foreach ($d in Get-ChildItem -Directory $stage) {
  # 包里带发布号（v0.1），日期只留在 VERSION.txt 里 —— Release 资产名要一眼看出是哪一版
  $zip = Join-Path $outRoot ("ztgui-v$Version-" + (($d.Name -replace '^ztgui-', '')) + '.zip')
  $isMac = $d.Name -like '*macos*'
  New-DistZip $d.FullName $zip $isMac
  # 自证：条目名必须是 `/`；二进制都在；Mac 包里执行位必须写上
  $a = [IO.Compression.ZipFile]::OpenRead($zip)
  $names = @($a.Entries | ForEach-Object { $_.FullName })
  $modes = @{}
  foreach ($e in $a.Entries) { $modes[$e.FullName] = (($e.ExternalAttributes -shr 16) -band 0xFFFF) }
  $a.Dispose()
  $bad = @($names | Where-Object { $_ -match '\\' })
  if ($bad.Count -gt 0) { throw "zip 条目名里有反斜杠（Mac 上解不开）：$zip -> $($bad -join ', ')" }
  $bins = @($names | Where-Object { $_ -match '^(bin/ztgui|run\.)' })
  $required = @('使用说明.txt', 'VERSION.txt', 'SHA256SUMS.txt')
  if ($isMac) {
    $required += @('run.command', 'bin/ztgui-arm64', 'bin/ztgui-x86_64')
  } else {
    $required += @('run.cmd', 'bin/ztgui-gui.exe')
    if ($d.Name -eq 'ztgui-windows-x86_64') {
      $required += 'bin/ztgui.exe'
      if (-not $SkipWails) { $required += 'bin/ztgui-gui-wails.exe' }
    }
  }
  foreach ($item in $required) {
    if ($item -notin $names) { throw "zip 缺少文件 $item ($zip)" }
  }
  if ($isMac) {
    foreach ($b in $bins) {
      if (($modes[$b] -band 0x49) -ne 0x49) { throw "Mac 包里 $b 没有执行位（解出来跑不了）：mode=0o$([Convert]::ToString($modes[$b],8))" }
    }
  }
  $h = (Get-FileHash -Algorithm SHA256 -Path $zip).Hash.ToLower()
  Write-Host ("  {0}  {1:N0} B  二进制={2}  sha256={3}" -f (Split-Path $zip -Leaf), (Get-Item $zip).Length, ($bins -join ','), $h)
}
# 发布级校验清单：每次打包**自动重算**（2026-12-01 现场漂过一次——重打二进制后忘了重算
# dist\SHA256SUMS-v*.txt，结果 Release 正文里是新哈希、资产里那份还是旧哈希，两边对不上）。
$relSums = New-Object Collections.Generic.List[string]
foreach ($f in Get-ChildItem -File $outRoot -Filter "ztgui-v$Version-*.zip" | Sort-Object Name) {
  $relSums.Add((Get-FileHash -Algorithm SHA256 -Path $f.FullName).Hash.ToLower() + "  " + $f.Name)
}
$relSumsPath = Join-Path $outRoot "SHA256SUMS-v$Version.txt"
[IO.File]::WriteAllText($relSumsPath, (($relSums -join "`n") + "`n"), (New-Object Text.UTF8Encoding $false))
Write-Output ("发布级校验清单：" + $relSumsPath)
foreach ($s in $relSums) { Write-Output ("  " + $s) }
Write-Host "OK：分发包在 $outRoot（暂存目录 $stage 留着，自己看一眼再删）"

<#
.SYNOPSIS
  用 PrintWindow 抓某个进程的窗口（CopyFromScreen 在锁屏/断线的 RDP 会话里会 "handle is invalid"，
  那种情况下 PrintWindow 仍然能从窗口自己的 DC 取到内容）。
.PARAMETER ProcessName
  进程名（不带 .exe）。
.PARAMETER Out
  PNG 输出路径。
.PARAMETER NoRestore
  不去恢复/置前窗口（默认会 SW_RESTORE + SetForegroundWindow 再等 1.2 秒：
  MyGo 在窗口不可见时**一帧都不画**，不置前截到的很可能是旧帧）。
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory=$true)][string]$ProcessName,
  [string]$Out = '',
  [switch]$NoRestore
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
# PS 5.1 的 Add-Type 不会自动带上 System.Drawing，必须显式引用（否则上面那段 C# 编不过）。
$drawing = ([System.Drawing.Bitmap].Assembly.Location)
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
using System.Drawing;
public class WinCap {
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
  [DllImport("user32.dll")] public static extern bool IsIconic(IntPtr h);
  [DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr h, IntPtr hdc, uint flags);
  [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr h, int n);
  [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
  // SW_RESTORE = 9
  public static bool Restore(IntPtr h) { return ShowWindow(h, 9); }
  public static bool ToForeground(IntPtr h) { return SetForegroundWindow(h); }
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int Left, Top, Right, Bottom; }
  public static Bitmap Capture(IntPtr h) {
    RECT rc; if (!GetWindowRect(h, out rc)) { throw new Exception("GetWindowRect 失败"); }
    int w = rc.Right - rc.Left, hh = rc.Bottom - rc.Top;
    if (w <= 0 || hh <= 0) { throw new Exception("窗口尺寸非法 " + w + "x" + hh); }
    Bitmap bmp = new Bitmap(w, hh, System.Drawing.Imaging.PixelFormat.Format32bppArgb);
    using (Graphics g = Graphics.FromImage(bmp)) {
      IntPtr hdc = g.GetHdc();
      // PW_RENDERFULLCONTENT(2)：DirectComposition/GPU 合成的窗口也要抓得到（Win 8.1+）
      bool ok = PrintWindow(h, hdc, 2);
      g.ReleaseHdc(hdc);
      if (!ok) { throw new Exception("PrintWindow 返回 false"); }
    }
    return bmp;
  }
}
'@ -ReferencedAssemblies $drawing
$p = Get-Process -Name $ProcessName -ErrorAction SilentlyContinue | Where-Object { $_.MainWindowHandle -ne 0 } | Select-Object -First 1
if (-not $p) { throw "找不到带主窗口的进程 $ProcessName" }
$h = $p.MainWindowHandle
# 最小化/被遮挡时 PrintWindow 仍能拿到内容，但内容可能是**旧帧**：MyGo 在窗口不可见时
# 一帧都不画（spike 实测）。所以默认先把窗口恢复并置前，等两秒让它出帧，再截。
# 不想要这个行为的场合（比如就想看「最小化时画面停在哪」）用 -NoRestore。
if (-not $NoRestore) {
  if ([WinCap]::IsIconic($h)) { [void][WinCap]::Restore($h) }
  [void][WinCap]::ToForeground($h)
  Start-Sleep -Milliseconds 1200
}
if ([WinCap]::IsIconic($h)) { throw '窗口最小化了（-NoRestore 下不去恢复）' }
if (-not $Out) { $Out = "shot_$ProcessName_$(Get-Date -Format yyyyMMdd_HHmmss).png" }
$bmp = [WinCap]::Capture($p.MainWindowHandle)
$bmp.Save($Out, [System.Drawing.Imaging.ImageFormat]::Png)
Write-Host ("已存：{0}  {1}x{2}" -f $Out, $bmp.Width, $bmp.Height)
$bmp.Dispose()

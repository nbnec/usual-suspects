# Capture the running Usual Suspects window itself (PrintWindow into a memory DC; never a screen DC), unelevated.
#   pwsh -File capture-window.ps1 -Out C:\path\w.png [-Frames 3 -Every 1]   -> w-01.png ... when Frames > 1
param([Parameter(Mandatory)][string]$Out, [int]$Frames = 1, [double]$Every = 1)
$ErrorActionPreference = 'Stop'
function Fail($m) { [Console]::Error.WriteLine("capture-window: $m"); exit 1 }
Add-Type -TypeDefinition @'
using System; using System.Runtime.InteropServices; using System.Text;
public static class Cap {
  delegate bool EnumProc(IntPtr h, IntPtr l);
  [DllImport("user32.dll")] static extern bool EnumWindows(EnumProc p, IntPtr l);
  [DllImport("user32.dll", CharSet=CharSet.Unicode)] static extern int GetWindowText(IntPtr h, StringBuilder s, int n);
  [DllImport("user32.dll")] public static extern bool IsIconic(IntPtr h);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
  [DllImport("user32.dll")] static extern bool GetWindowRect(IntPtr h, out RECT r);
  [DllImport("user32.dll")] static extern bool GetClientRect(IntPtr h, out RECT r);
  [DllImport("user32.dll")] static extern bool ClientToScreen(IntPtr h, ref POINT p);
  [DllImport("user32.dll")] static extern bool PrintWindow(IntPtr h, IntPtr dc, uint flags);
  [DllImport("user32.dll")] static extern IntPtr GetDC(IntPtr h);
  [DllImport("gdi32.dll")] static extern IntPtr CreateCompatibleDC(IntPtr dc);
  [DllImport("gdi32.dll")] static extern IntPtr CreateCompatibleBitmap(IntPtr dc, int w, int h);
  [DllImport("gdi32.dll")] static extern IntPtr SelectObject(IntPtr dc, IntPtr o);
  [DllImport("gdi32.dll")] static extern bool DeleteObject(IntPtr o);
  [DllImport("gdi32.dll")] static extern bool DeleteDC(IntPtr dc);
  [DllImport("user32.dll")] static extern int ReleaseDC(IntPtr h, IntPtr dc);
  [StructLayout(LayoutKind.Sequential)] struct POINT { public int X, Y; }
  [StructLayout(LayoutKind.Sequential)] struct RECT { public int L, T, R, B; }
  // flat array: hwnd0, pid0, hwnd1, pid1, ...
  public static long[] Find(string title) {
    long[] r = new long[0];
    EnumWindows((h, l) => { var sb = new StringBuilder(256); GetWindowText(h, sb, 256);
      if (sb.ToString() == title && IsWindowVisible(h)) { uint pid; GetWindowThreadProcessId(h, out pid); Array.Resize(ref r, r.Length + 2); r[r.Length - 2] = (long)h; r[r.Length - 1] = pid; }
      return true; }, IntPtr.Zero);
    return r;
  }
  // Returns an HBITMAP the caller frees with Free(), 0 if a GDI call or PrintWindow fails, -1 if the window rect is under 300x200. The memory DC is compatible with the window's own DC (a size/format template only; nothing is read from the screen).
  public static long Shot(IntPtr h) {
    // (windows-only; System.Drawing types are avoided so the same script compiles on PowerShell 5 and 7)
    RECT rc; GetWindowRect(h, out rc); int w = rc.R - rc.L, ht = rc.B - rc.T;
    if (w < 300 || ht < 200) return -1; // minimized stubs and slivers are useless
    IntPtr wdc = GetDC(h); if (wdc == IntPtr.Zero) return 0;
    IntPtr mdc = CreateCompatibleDC(wdc); if (mdc == IntPtr.Zero) { ReleaseDC(h, wdc); return 0; }
    IntPtr bmp = CreateCompatibleBitmap(wdc, w, ht); if (bmp == IntPtr.Zero) { DeleteDC(mdc); ReleaseDC(h, wdc); return 0; }
    IntPtr old = SelectObject(mdc, bmp);
    bool ok = PrintWindow(h, mdc, 2);
    SelectObject(mdc, old); DeleteDC(mdc); ReleaseDC(h, wdc);
    if (!ok) { DeleteObject(bmp); return 0; }
    return (long)bmp;
  }
  // Client area inside the Shot bitmap: x, y, w, h (bitmap origin = window rect origin).
  public static int[] Client(IntPtr h) {
    RECT w, c; GetWindowRect(h, out w); GetClientRect(h, out c); POINT p; p.X = 0; p.Y = 0; ClientToScreen(h, ref p);
    return new int[] { p.X - w.L, p.Y - w.T, c.R - c.L, c.B - c.T };
  }
  public static void Free(long bmp) { DeleteObject((IntPtr)bmp); }
}
'@
Add-Type -AssemblyName System.Drawing

$title = 'Usual Suspects'
$f = [Cap]::Find($title); $h = $null
for ($k = 0; $k -lt $f.Length; $k += 2) {
    if ((Get-Process -Id $f[$k + 1] -ErrorAction SilentlyContinue).ProcessName -eq 'usualsuspects') { $h = [IntPtr]$f[$k]; break }
}
if (-not $h) { Fail "no visible '$title' window owned by usualsuspects.exe" }
if ([Cap]::IsIconic($h)) { Fail 'window is minimized; restore it, then re-run' }
for ($i = 1; $i -le $Frames; $i++) {
    if ($i -gt 1) { Start-Sleep -Milliseconds ([int]($Every * 1000)) }
    $hb = [Cap]::Shot($h)
    if ($hb -eq -1) { Fail 'window rect is smaller than 300x200 (minimized or hidden?); restore it, then re-run' }
    if (-not $hb) { Fail 'PrintWindow (or a GDI call) returned 0' }
    $bmp = [Drawing.Bitmap]::FromHbitmap([IntPtr]$hb); [Cap]::Free($hb)
    # blank check on the client area only: the title bar is drawn by DWM and is never blank
    $c = [Cap]::Client($h); $cx = [Math]::Max(0, $c[0]); $cy = [Math]::Max(0, $c[1])
    $cw = [Math]::Min($c[2], $bmp.Width - $cx); $ch = [Math]::Min($c[3], $bmp.Height - $cy)
    if ($cw -lt 1 -or $ch -lt 1) { Fail 'client area is empty' }
    $seen = [System.Collections.Generic.HashSet[int]]::new()
    for ($x = 0; $x -lt 64; $x++) { for ($y = 0; $y -lt 64; $y++) {
        [void]$seen.Add($bmp.GetPixel($cx + [int]($x * ($cw - 1) / 63), $cy + [int]($y * ($ch - 1) / 63)).ToArgb()) } }
    if ($seen.Count -lt 2) { Fail 'client area is a single colour (blank capture)' }
    $path = if ($Frames -gt 1) { [IO.Path]::ChangeExtension($Out, $null).TrimEnd('.') + ('-{0:00}.png' -f $i) } else { $Out }
    $bmp.Save($path, [Drawing.Imaging.ImageFormat]::Png); $bmp.Dispose()
    Write-Output $path
}

# Installing, updating and uninstalling

The short version is in the [README](../README.md). This page holds the details. `<folder>` is the folder you extracted
the release to.

## Before you start

- **PowerShell 7.** Install it with `winget install Microsoft.PowerShell`. Without winget (Windows LTSC, Server), use the
  x64 MSI of a 7.6 release (`PowerShell-7.6.<n>-win-x64.msi`; 7.7 publishes no MSI) from
  <https://github.com/PowerShell/PowerShell/releases>.
- **The account.** The administrator account that runs the installer must be the account signed in at the desktop,
  because the window's access to the collector is granted to that account. Open PowerShell 7 with **Run as
  administrator** from your own session. If the elevated shell runs as another user, the installer refuses. A local,
  domain or Microsoft Entra ID (Azure AD) account works.
- **Remote Desktop.** Windows reports no console user in a Remote Desktop session. The installer then accepts the
  account of the elevated shell only when the desktop of that session (its `explorer.exe`) runs as the same account. When
  that cannot be told, it refuses and says why.

## What the installer does

`& '<folder>\install.ps1' -WhatIf` lists every step and changes nothing; it needs no elevation. The real run, in an
elevated PowerShell 7:

1. checks the elevation, the account, and the files it will copy against `SHA256SUMS`;
2. checks that the window is closed;
3. creates and locks `C:\ProgramData\usualsuspects`, and copies `usualsuspects.exe`, `daybook.exe`, `constable.exe`,
   `whodunit.exe` and `usualsuspects.ico` to `C:\Program Files\usualsuspects`;
4. registers and starts two scheduled tasks, `\usualsuspects\daybook` and `\usualsuspects\constable`, which run as
   SYSTEM;
5. waits until both have written fresh data, up to about 3 minutes on a busy computer;
6. opens the window as you, without elevation. The window adds itself to the Start menu.

If a step fails, the installer says what to run next.

`-JobsFile '<full path>'` also writes `jobs_file` into the collector's settings file; see
[collector-settings.md](collector-settings.md).

To check the extracted files yourself first:

```powershell
Set-Location '<folder>'
Get-Content .\SHA256SUMS | ForEach-Object {
    $hash, $name = $_ -split '  ', 2
    if ((Get-FileHash -LiteralPath $name -Algorithm SHA256).Hash -ne $hash.ToUpper()) { "MISMATCH: $name" }
}
```

No output means every file matches. `SHA256SUMS` travels in the zip, so it detects damage only. The hash in the release
notes is the check to do before you unzip.

## Update

Close the window and run `install.ps1` from the newer release, elevated. It stops the collectors, replaces the files and
starts them again. The history and the settings are kept.

## Uninstall

Close the window, then in an elevated PowerShell 7:

```powershell
& '<folder>\uninstall.ps1'
```

It needs `usualsuspects-common.ps1` beside it, which is why you keep the release folder. It

- removes the two tasks and their folder in Task Scheduler, and stops `constable`'s kernel trace;
- removes `C:\Program Files\usualsuspects`;
- after you type `yes`, removes `C:\ProgramData\usualsuspects` with all history;
- prints one command for your own account, which removes the Start menu entry, the notification registration and
  `%LOCALAPPDATA%\usualsuspects`. Run it in an ordinary PowerShell 7, not an elevated one.

`-KeepData` keeps `C:\ProgramData\usualsuspects` and `%LOCALAPPDATA%\usualsuspects`. `-WhatIf` lists the steps and changes
nothing.

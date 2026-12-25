# Usual Suspects

> “Round up the usual suspects.”
> Captain Renault, *Casablanca* (1942), standing next to the man who did it.

When something is off, the reflex is to round up the usual suspects. With a computer, the usual suspects are
the browser, the antivirus, “something updating in the background”. Socrates complained about charges of
that kind at his trial, some twenty-four centuries ago: ready-made, brought by those with no knowledge of
the real events.

Usual Suspects keeps a second-by-second history of what programs do to the CPU, memory, GPU, disks and network
of a Windows PC, so the charge can be checked against the evidence. It can keep a similar history for one Linux server of your own.

I wrote it for my own setup and I’m hoping it would be useful for anyone who looks after theirs, is OK with CLI,
and would rather know than guess. There is no account and no online service, and the history stays local.

I rely on Claude to debug, diagnose, and interpret, so the Usual Suspects are geared toward use with a capable model.
The tool itself sends nothing to one: you decide what to show it.

Version 0.4.0, a pre-release: see [Compatibility](#compatibility).

## The cast

- **`usualsuspects.exe`**, the main window: shows the history, provides options.
- **`daybook`**, the collector that writes the history, one entry every second; a day book in the old ledger sense. Runs as
  a scheduled task under the SYSTEM account.
- **`constable`**, the officer on the network beat; counts traffic per program from the Windows kernel’s network
  trace. Also runs as a SYSTEM task.
- **`whodunit`**, the command line. It puts a question to the history and prints the answer.

## Reading the window: notice, look closer, ask

Holmes put Watson down once: “You see, but you do not observe.” The window is laid out for observing, and
the intended use is older than either of them: do not accuse, ask.

The window has up to four tabs:

- **Network**: live traffic of the network adapter, of Firefox, of the Tailscale tunnel and of everything else together,
  a table of the busiest programs, and latency to your router.
- **Your server**, under the name you give it: the same kind of view for one Linux server. It appears only when you
  configure one.
- **This computer**: CPU, memory, GPU, disks, network by program, battery, processes and events.
- **Settings**: display, red flags and notifications, and what the process actions may do.

![The "This computer" tab with one hour of synthetic demo data and a selected range](docs/this-computer.png)

Synthetic demo data; the tab “demo” stands for your server.

1. **Notice.** On **This computer** and on the server tab, a line in the top bar shows the red flags raised for that
   machine. A Critical flag on this computer can also become a Windows notification, or a small file for an alert sender
   of your own; Warnings too, if you choose so per flag. Both are off until you turn them on.
2. **Direct attention.** Right-click a program and select **Highlight in charts**: it stands out on every chart that
   shows it. Right-click a moment on a chart and select **Pin here** to hold it still.
3. **Drill down.** Every view of **This computer** except **Overview** states the question it answers. **GPU** asks
   “What used the GPU?”, **Memory** “Who holds the memory?”, **Waiting** “What is waiting, and on what?” The others are
   **CPU**, **Disk** (with reads and writes by process), **Processes** and **Events**.
4. **Focus.** Drag across a chart to select a range. **Zoom** shows the range at its real resolution, **Rank** shows or
   hides the list of programs whose use rose most against the same length of time before it, and **Show details**, in the
   right-click menu of a process, opens a single one.
5. **Formulate the question.** **Copy details for your AI** puts on the clipboard where and when you looked, what you
   highlighted, your latest note on the range, the busiest processes and, for a range of up to one hour, the `whodunit`
   command that reads the range back. For a server that command holds its address and the path of your key file: check
   the text before you paste it. It never holds a command line. **Note** pins a line of your own to the range.
6. **Put the question.** `whodunit` prints every second of a range, ranks the programs that used most over a range
   (`top`, by CPU, memory or I/O, anywhere in the 7 days of history), or lists the processes as they stand, as text
   for a script or a file. `top` sums per program by default; each second records only its top processes, so memory and
   I/O per program are lower bounds. `top -per group` reads the per-group totals over all processes instead (groups
   outside a second's top 25, scheduled tasks aside, are summed as `other`). Its memory column is the private working
   set (RSS or anonymous memory on a server):

   ```powershell
   & 'C:\Program Files\usualsuspects\whodunit.exe' range -from 2026-12-01T14:00:00Z -to 2026-12-01T14:10:00Z
   & 'C:\Program Files\usualsuspects\whodunit.exe' procs
   & 'C:\Program Files\usualsuspects\whodunit.exe' top -last 1h
   ```

7. **Decide.** Only then end a process, change its priority or restart a service, from the process table. Some of
   these ask for an administrator.

The history owns up to its gaps. If the collector was under load and scanned processes only every 10 seconds, the
copied details say so.

## Requirements

- 64-bit Windows 10 or 11, used from a desktop session. Tested on Windows 11 (build 26100); Windows 10 is untested.
- PowerShell 7. Windows does not bring it: `winget install Microsoft.PowerShell`
  ([without winget](docs/install.md#before-you-start)). The scripts refuse Windows PowerShell 5.1.
- An administrator account that is also the account signed in at the desktop. A local, domain or Microsoft Entra ID
  account works; [docs/install.md](docs/install.md) says how a Remote Desktop session is treated.
- For the optional server: 64-bit Linux with systemd, sshd, python3 and root access, and the Windows OpenSSH client on
  the PC.

## Install and first run

1. Download the zip from the releases page, <https://github.com/nbnec/usual-suspects/releases>. Before you unzip it, compare
   its SHA-256 with the one in the release notes:

   ```powershell
   Get-FileHash '<path to the zip>'
   ```

   If the two differ, delete the zip and run nothing from it. If they match, the download arrived intact. That does not
   prove who published it, because the zip and the notes come from the same page.
2. Right-click the zip, select **Extract All** and choose a folder you keep. You need it again to uninstall.
3. Files from the internet carry a mark, and PowerShell refuses to run unsigned scripts that have it. Open PowerShell 7
   and clear the mark on the extracted folder:

   ```powershell
   Get-ChildItem '<folder>' -Recurse | Unblock-File
   ```

4. Optional: list what the installer would do, without changing anything: `& '<folder>\install.ps1' -WhatIf`
5. Open PowerShell 7 with **Run as administrator** and run `& '<folder>\install.ps1'`

The programs and scripts are not code-signed. In a test on a clean Windows 11 Enterprise LTSC (build 26100), steps 2 to 5
brought up no Windows warning besides the usual administrator prompt for PowerShell. Not tested: your browser’s own
warning about the download, and a PC with Smart App Control turned on.

The installer checks the programs against `SHA256SUMS`, copies them to `C:\Program Files\usualsuspects`, starts both
collectors and waits for their first data, up to 3 minutes on a busy computer. When it finishes, the window opens and
appears in the Start menu. If the installer says the window did not open, start
`C:\Program Files\usualsuspects\usualsuspects.exe` once yourself.

To update, close the window and run `install.ps1` from the newer release; the history is kept.

To uninstall, close the window and, in PowerShell 7 opened with **Run as administrator**, run
`& '<folder>\uninstall.ps1'`, where `<folder>` is the one you installed from. It asks before it deletes the history. At
the end it prints one more command, for the Start menu entry and the window’s own settings: run that one in an ordinary
PowerShell 7.

## What it records, and what leaves the machine

A collector that reads everything ought to say so plainly.

- **What:** every process, with its name, account, CPU, memory and I/O; for running ones also path and command line;
  traffic per program; GPU load, battery, disks, adapters, connections and services.
- **How often:** every second. On Windows the process list is scanned every 2 seconds, on a server every second.
- **Command lines:** masked for passwords and tokens before they are stored. This is best effort: common shapes, not
  every secret ([docs/masking.md](docs/masking.md)). They are not kept in the history, except in the 5-minute recordings
  saved when the machine is in trouble (at most 50 files, kept 7 days). The window shows them masked too, until you
  select **Reveal** for one process: then that line is shown unmasked, and stored nowhere.
- **Where, and for how long:** on the PC, in `C:\ProgramData\usualsuspects`. Only SYSTEM and administrators can open the
  collector’s files. The window, `whodunit` and any other program running under the account that installed it can read the
  history through the collector, without elevation. 1-second history and 1-minute summaries are kept for 7 days, hourly
  summaries for up to about five weeks. The window keeps its own network history and action log in
  `%LOCALAPPDATA%\usualsuspects` for 30 days (older ones go when the window starts). On a server: 1-second history for
  7 days, 1-minute for 30 days, hourly for 2 years.
- **Disk space:** the window’s network history takes about 5 MB a day, about 155 MB for its 30 days (measured on one
  PC, November 2026). 1-second history pauses while the data drive has less than 2 GB free; the summaries carry on.
- **What leaves the machine:** with default settings, none of this. There is no telemetry and no update check. The window
  pings your router, uses ssh to reach your server if you configure one, and opens a web search only when you select
  **Search the web for this program**. The first search with each search engine shows you the address and asks.
- **Media servers (optional, off until you set them up):** the collector can ask Jellyfin, Navidrome, gonic or
  Audiobookshelf what is playing. On Windows, Jellyfin sessions are kept without user name, title and player. For the
  other three on Windows, and for all four on a server, each session’s user name, title and player are kept in the
  history and sent to the window. In the hourly history, titles older than 90 days are replaced by a count per user.
- **Other people on the same PC:** both collectors read every user’s processes, and any local user can read the traffic
  per program, with each program’s full path. Read [docs/trust-model.md](docs/trust-model.md) before you install on a
  shared machine.

## Limits

- **Windows desktop only.** The window and `whodunit` are built for Windows only, so without a Windows PC there is
  nothing to read the history with. The server collector still runs on its own and can alert you through a program you
  name.
- **One server per window.** Several servers in one window are not in this release. You can install the collector on
  each server (each alerts on its own), read any of them with `whodunit -host remote -remote user@host`, and switch the
  window to another server by editing the `remote` keys in its settings file and restarting it.
- **Full GPU detail on NVIDIA only.** Name, clocks, power and temperature come from NVIDIA’s own library. An Intel
  GPU has a load chart, read from Windows performance counters; any other GPU, AMD included, shows only as a load line in
  **Overview**.
- **Short-lived processes.** On Windows a process that starts and exits between two scans may not appear, because the
  process list is scanned every 2 seconds. Set `proc_scan_sec = 1` in the collector’s settings file to scan every
  second.
- **The busiest processes only.** For each second the history keeps the 20 processes that lead in CPU and the 20 that
  lead in memory, on Windows also those that lead in I/O and GPU use. A quiet one may be missing from a past range.
  Raise `top_n` in the collector’s settings file to keep more.

More in [docs/known-limits.md](docs/known-limits.md).

## Compatibility

This is version 0.4.0; `& 'C:\Program Files\usualsuspects\daybook.exe' --version` prints the version you have and the
commit it was built from. Before version 1.0 nothing is a stable interface: the stream and its names, the settings
file, the collector’s settings keys, the history files, `whodunit`’s options and output, and the alert files and alert
command may all change between releases. Run the window and the collectors from the same release.

## The optional server

The server runs `daybook` built for Linux, as a systemd service under its own user, and listens on no network port.
The window reaches it over ssh with a key that can only start the stream. Every 5 minutes the server checks its
collector and any storage you configure, and can call a program you name to alert you, whether a window is connected
or not.

Copy the file `daybook` (the Linux program, no extension) from the release folder into its `deploy` folder, then set up
the server with `deploy\README.md` (`daybook/deploy/README.md` in the source). Connect once by hand, so that ssh can show
you the server’s host key and remember it: `ssh -i "$env:USERPROFILE\.ssh\daybook_stream" daybook@<server address>`. The
window cannot answer that question for you. Stop the command with Ctrl+C. Then name the server in the window’s settings
file, `%LOCALAPPDATA%\usualsuspects\settings.json`, with the window closed:

```json
{
  "remote": { "name": "box1", "address": "192.0.2.10" }
}
```

If the file already exists, add the `remote` block to it. The other `remote` keys are in
[docs/settings.md](docs/settings.md).

## Why this name

“Usual Suspects” is both the universal starting point and the mistake this program exists to end. When a machine is slow,
the same programs get blamed out of habit. A record of that second either supports the charge or clears it.

A police station’s running ledger was once called a day book: it says what happened and nothing about guilt.
A constable is the officer on the beat.
A whodunit is the question itself.
The suspects are programs, not people, and the window accuses none of them: it shows the record, says where the record has
gaps, and leaves the verdict to you.

## Licence

Copyright (C) 2026 Nbnec Uhjfy

GPL-3.0-or-later, for the whole repository; see [LICENSE](LICENSE). Third-party components and their licences are in
[THIRD_PARTY.md](THIRD_PARTY.md).

## Where to go next

- [Installing, updating and uninstalling](docs/install.md), in detail
- [Settings of the window](docs/settings.md)
- [Settings of the collector](docs/collector-settings.md)
- [Masking of command lines](docs/masking.md)
- [Trust model](docs/trust-model.md)
- [Resource caps](docs/resource-caps.md)
- [Building from source](docs/building.md)
- [Known limits](docs/known-limits.md)
- Server setup: `deploy\README.md` in the release folder, `daybook/deploy/README.md` in the source
- [Contributing](CONTRIBUTING.md)
- Problems and ideas: <https://github.com/nbnec/usual-suspects/issues>

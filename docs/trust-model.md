# Trust model

Read this before you install on a machine other people use.

## What runs, and as whom

| Program | Runs as |
|---|---|
| `usualsuspects.exe`, the window | you, without elevation |
| `daybook.exe`, the collector | the scheduled task `\usualsuspects\daybook`, as SYSTEM |
| `constable.exe`, the network collector | the scheduled task `\usualsuspects\constable`, as SYSTEM |
| `whodunit.exe`, the command line | you; it only reads |

The two SYSTEM tasks read every process, including other users' processes and their command lines. The lines are masked
before they are stored; who can ask for an unmasked one is said under [The folders](#the-folders). Reading every process
is what the tasks are for. `constable` needs SYSTEM because it reads the Windows kernel's network trace. Whoever can
replace these programs owns the machine, so the folders are locked.

## The folders

- **`C:\Program Files\usualsuspects`**: SYSTEM and administrators write, users read and run. The installer checks every file it
  copies against `SHA256SUMS`, before and after.
- **`C:\ProgramData\usualsuspects`**: SYSTEM and administrators have full control, users read, nothing is inherited. In it:
  - `daybook` (history, logs, recordings, `daybook.conf`): SYSTEM and administrators only. Nobody else can even read it.
  - `daybook-stream` (the socket the window reads): SYSTEM and administrators, and the account that ran the installer.
    Every program running under that account can ask the collector through it, without elevation: for the history, for the
    processes of all users, and for the command line of a process, also unmasked when the process belongs to an ordinary
    user account. Another standard user cannot use the socket.
  - `constable` (network state): every local user can read the traffic per program, with each program's full path.

## What the programs send

There is no telemetry and no update check. The only traffic Usual Suspects itself causes:

- pings to your router, and to a second address if you set `net.ping2`;
- `ssh.exe` to your own server, if you configure one, or if you run `whodunit -host remote`;
- a web search, only when you select **Search the web for this program**. It opens your browser at the engine you chose in
  Settings (DuckDuckGo by default) with the program's name and company in the address. The first search with each engine
  shows you the exact address and asks. Once you approve it, later searches with that engine open at once;
- if you set up media servers: the collector's requests to the addresses you gave it;
- on a server, if you set the keys for them: pings to `internet_addr` and `watcher_ip`, checks of `mount_host`, the local
  `tailscaled` socket, the media servers, and rclone's own request for free space;
- if you set `pipeline_dir`: while an upload runs, the window reads `%LOCALAPPDATA%\media-upload\rclone-rc.json` and asks rclone,
  at the address that file names and with the user name and password in it, how many bytes it has sent. The window does not
  check that the address is on this machine.

## What listens

- The collectors listen on no network port. The server's collector does not either: the window reaches it over ssh.
- The window listens on UDP port 47811 of `127.0.0.1`, where `constable` sends the traffic figures every 250 ms. Any local
  process can send to that port, or take it first. On a shared machine another user could therefore falsify or suppress the
  **Network** charts. They cannot change the process data, which comes over the locked socket.

## Administrator actions

The window runs without elevation. When you end a process, change its priority, or stop or restart a service, and Windows
requires an administrator for it, a UAC prompt appears for that one action.

- The prompt starts the installed copy, `C:\Program Files\usualsuspects\usualsuspects.exe`, never a file from your profile.
- The window passes identifiers only: process ID, start time, action, value, service name, the confirmed members of a
  process tree and the path of a result file. The elevated copy reads everything else itself and checks the rules again.
  Processes that Windows marks as critical are never ended.
- The elevated copy must be identical to the running window, or the action is refused. A window started from another
  folder, such as the extracted release, shows its data but gets no administrator actions.
- The window never runs anything on your server. It shows lines for you to copy.

## Do not open the data folder in Explorer

Do not open `C:\ProgramData\usualsuspects\daybook` in Explorer and select **Continue** when it asks for permission. That
permanently gives your account full control of a folder SYSTEM writes to, which weakens the protection above.

If it happens anyway, the next run of `install.ps1` stops the collectors and takes that entry off again, but only after it
finds no link in the folder and no file owned by anyone except SYSTEM or administrators. Any other change makes it refuse
and print how to move the folder aside. Nothing is deleted.

Read the logs from an elevated PowerShell 7 instead:

```powershell
Get-Content 'C:\ProgramData\usualsuspects\daybook\daybook.log' -Tail 50
Get-Content 'C:\ProgramData\usualsuspects\constable\constable.log' -Tail 50
```

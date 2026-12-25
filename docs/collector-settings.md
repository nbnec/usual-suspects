# Settings of the collector: `daybook.conf`

- On Windows: `C:\ProgramData\usualsuspects\daybook\daybook.conf`. The folder is for administrators only. A missing file means
  all defaults.
- On a Linux server: `/etc/daybook/daybook.conf`.

One `key = value` per line; a line that starts with `#` is a comment. An unknown or repeated key, a bad value or an empty
text value stops `daybook` at start. On Windows the error, with the line, is appended to
`C:\ProgramData\usualsuspects\daybook\daybook.log`, and `install.ps1` shows the end of that log. On Linux it goes to the
journal (`journalctl -u daybook`). Whole numbers must be positive unless the table says otherwise.

Restart the Windows collector after a change, in an elevated PowerShell 7:

```powershell
Stop-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'; Start-ScheduledTask -TaskPath '\usualsuspects\' -TaskName 'daybook'
```

On a server: `systemctl restart daybook`, as root.

## Both systems

| Key | Windows default | Linux default | Meaning |
|---|---|---|---|
| `top_n` | `20` | `20` | How many processes are kept per second for each measure (CPU and memory; on Windows also I/O and GPU). |
| `proc_scan_sec` | `2` | `1` | Seconds between process scans: only 1, 2 or 5. |
| `disk_floor_bytes` | `2147483648` | `2147483648` | Below this much free space on the data drive, 1-second history pauses and the summaries continue. Zero is allowed. |
| `t1_days` | `7` | `30` | Days of 1-minute history. |
| `t2_days` | `7` | `0` | Days of hourly history, removed in whole month files, so an hour can stay about a month longer. `0` means 2 calendar years. |
| `mask_extra_file` | `C:\ProgramData\usualsuspects\daybook\mask-extra.conf` | `/etc/daybook/mask-extra.conf` | Your own masking rules; see [masking.md](masking.md). |
| `pace_reads` | `on` | `on` | `on` or `off`. Reads of the history pace themselves to 0.8 of the CPU cap, so they leave the next 1-second sample most of its budget. They run at full speed when no cap is known, and on Windows while the cap is at its ceiling. |
| `data_dir` | `C:\ProgramData\usualsuspects\daybook` | `/var/lib/daybook` | History and log folder. On Windows, leave it: the installer locks that folder. |
| `socket_path` | `C:\ProgramData\usualsuspects\daybook-stream\stream.sock` | `/run/daybook/stream.sock` | The stream's socket. On Windows, leave it: the window and `whodunit` look there. |
| `media_cred_path` | `C:\ProgramData\usualsuspects\daybook\media.conf` | `$CREDENTIALS_DIRECTORY/media` under systemd, else `/etc/daybook/credentials` | Media server addresses and credentials (below). |

## Windows only

| Key | Default | Meaning |
|---|---|---|
| `cpu_floor_pct` | `15` | The CPU cap while the machine is busy, in % of one core. 1 to CPU count x 100, at most `cpu_ceiling_pct`. When it applies is in [resource-caps.md](resource-caps.md). |
| `cpu_ceiling_pct` | `50` | The CPU cap while the machine is quiet, in % of one core. |
| `cpu_rate` | unset (the cap adapts) | A fixed cap instead, 1 to 10000, in hundredths of a percent of the whole machine. Not together with the two keys above. |
| `mem_limit_mb` | `300` | Memory limit of the process, in MiB. |
| `ws_min_mb` | `200` | Memory Windows may not take away from the collector under memory pressure, in MiB. 0 = off, else 16 up to 3/4 of `mem_limit_mb`. |
| `mem_lock_mb` | `384` | Budget for locking the collector's own memory into RAM, in MiB. 0 = off, else 32 up to `mem_limit_mb` + 256. |
| `jobs_file` | unset (off) | Path of a private list of scheduled jobs, a `.psd1` file, used to name groups of processes. Leave it unset. |
| `job_wrapper` | unset (off) | File name of a script that wraps scheduled jobs and carries `-Name "<job>"` on its command line. Its processes are grouped under that job name. |
| `constable_file` | `C:\ProgramData\usualsuspects\constable\constable.json` | Where the collector reads `constable`'s traffic per program. |
| `nvml_path` | `C:\Windows\System32\nvml.dll` | NVIDIA's library for GPU detail. |

## Linux only

Every probe here is off until you set its key.

| Key | Default | Meaning |
|---|---|---|
| `internet_addr` | empty (off) | Address pinged for internet latency. |
| `watcher_ip` | empty (off) | Address of the PC that runs the window, pinged from the server. For the traffic counter it must be the PC's Tailscale address, and `tailscale_socket` must be set. |
| `tailscale_socket` | empty (off) | Socket of `tailscaled`, for the traffic between the server and that PC. |
| `cifs_share` | empty (off) | Part of the CIFS share's name in the statistics file, for the mount's traffic. |
| `cifs_stats` | `/proc/fs/cifs/Stats` | That statistics file. |
| `mount_path` | empty (off) | Mount point of a network share. |
| `mount_host` | empty (off) | Its host. Empty means no mount probes. |
| `mount_port` | 445 when `mount_host` is set | Its port. |
| `space_remote` | empty (off) | rclone remote whose free space the `daybook-space` timer reads. Empty means no timer. |
| `space_file` | `/var/lib/daybook/space.json` | The file that timer writes. |
| `names_file` | `/var/lib/daybook/containers.json` | Container names, written by the `daybook-names` timer. |

## Media servers

The collector can ask Jellyfin, Navidrome, gonic and Audiobookshelf what is playing. Without the file named by
`media_cred_path`, or with no address in it, nothing is asked. The file holds `KEY=value` lines with these keys:
`JELLYFIN_URL`, `JELLYFIN_KEY`, `NAVIDROME_URL`, `NAVIDROME_USER`, `NAVIDROME_PASS`, `GONIC_URL`, `GONIC_USER`,
`GONIC_PASS`, `ABS_URL`, `ABS_TOKEN`. It holds passwords in plain text, in a folder that only administrators can read; do
not create it unless you want this.

What is kept of a session: the app, when it started, its bitrate and how it is played where the server says so, and

| | User name, title, player |
|---|---|
| Jellyfin, on Windows | not kept |
| Navidrome, gonic, Audiobookshelf, on Windows | kept, and sent to the window |
| all four, on a server | kept, and sent to the window |

In the hourly history, titles older than 90 days are replaced by a count per user.

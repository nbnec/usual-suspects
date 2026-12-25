# daybook on a Linux server: deploy files

daybook samples a Linux server every second (host, cgroups, processes, optional probes, optional media-app sessions),
keeps tiered history in `/var/lib/daybook`, and streams frames to the Usual Suspects window over SSH with a forced command. It
listens on no network port. This folder holds everything the server side needs; `install-daybook.sh` does the install.

You need: a Linux server with systemd, `sshd`, `python3` (for the helper scripts) and root access; the Linux binary
`daybook` placed next to `install-daybook.sh` in this folder (in a release it is in the folder above; from source, build it
with `go build -trimpath -o deploy/daybook .` in the `daybook` module with `GOOS=linux` and `GOARCH=amd64`); and an SSH key
pair for the window.

## Files

| File | Installs to | What it is |
|---|---|---|
| `daybook.service` | `/etc/systemd/system/` | the collector: user `daybook`, no capabilities, `ProtectSystem=strict`, writable only `/var/lib/daybook` and `/run/daybook`, `CPUQuota=10%`, `MemoryMax=200M`, restarts after failure |
| `daybook-names.service` + `.timer`, `daybook-names` | `/etc/systemd/system/`, `/usr/local/sbin/` | root, every minute: `docker ps` names to `/var/lib/daybook/containers.json` (daybook has no docker access). Enabled only when `docker` is installed |
| `daybook-space.service` + `.timer`, `daybook-space` | same | root, every 15 min: `rclone about` of the storage behind `space_remote` to `/var/lib/daybook/space.json`. Enabled only when the conf sets `space_remote` |
| `daybook-flags.service` + `.timer`, `daybook-flags` | same | root, every 5 min: free space (an optional mount and an optional space file), collector health and collector memory checks; an alert is sent only when a check changes level |
| `daybook-flags.conf` | `/etc/daybook/daybook-flags.conf` (only if missing) | generic settings: no storage checks, no sender (alerts go to the journal), every threshold with its default |
| `52-daybook.conf` | `/etc/ssh/sshd_config.d/` | `Match User daybook`: root-owned key file, `ForceCommand /usr/local/bin/daybook stream`, no forwarding, no TTY |
| `authorized_keys.daybook.example` | (template) | the key line format; your real line goes in `authorized_keys.daybook` next to the script |
| `daybook.conf.example` | `/etc/daybook/daybook.conf` (only if missing; `--conf FILE` installs that file instead) | every config key with its default, commented out; the probe keys with no built-in are marked off and show an example value |
| `credentials.example` | `/etc/daybook/credentials` (only if missing) | media-app key names (Jellyfin, Navidrome, gonic, Audiobookshelf); values filled by hand, root:root 0600 |
| `install-daybook.sh`, `uninstall-daybook.sh` | (run, as root) | install and upgrade, removal; both take `--dry-run` |
| `.gitattributes` | (repo) | LF endings; `install-daybook.sh` refuses files with CR bytes |

## Install

1. **Make the window's key pair** on the machine that runs the window (PowerShell, not elevated). The window looks for the private
   key at `%USERPROFILE%\.ssh\daybook_stream` unless `remote.stream_key` in `settings.json` names another path; you create the file,
   Usual Suspects does not:

   ```powershell
   ssh-keygen -t ed25519 -f "$env:USERPROFILE\.ssh\daybook_stream" -C daybook-window@host
   ```

2. **Make the key line.** Copy `authorized_keys.daybook.example` to `authorized_keys.daybook` in this folder and replace `AAAA...` with the
   public key (the second field of `daybook_stream.pub`). It must stay exactly one line of the form
   `restrict,from="<addresses>",command="/usr/local/bin/daybook stream" ssh-ed25519 <key> [comment]`. The example's `from=` lists the Tailscale
   ranges (`100.64.0.0/10,fd7a:115c:a1e0::/48`), so the key works only from a tailnet address. If the window reaches the server by another
   route, replace the ranges with the address or CIDR range(s) the window connects from, comma-separated, no spaces. Keep `restrict` and
   `command=`: `install-daybook.sh` accepts any such list (IPv4 or IPv6 addresses or CIDRs) and refuses any other format.
3. **Write a conf** (optional). Copy `daybook.conf.example` to a file of your own, uncomment and set the keys you want (the ping
   targets, `watcher_ip`, the mount and space keys, `top_n`, `proc_scan_sec`, retention, `mask_extra_file`, `pace_reads`). An unknown or repeated key
   stops daybook at start and the log names the line. Without `--conf`, every optional probe stays off.
4. **Copy this folder to the server** (for example to `/root/daybook-deploy`), then on the server, as root:

   ```bash
   bash /root/daybook-deploy/install-daybook.sh --dry-run --conf /root/daybook-deploy/my-daybook.conf
   bash /root/daybook-deploy/install-daybook.sh --conf /root/daybook-deploy/my-daybook.conf
   ```

   `--dry-run` prints every action and changes nothing (no root needed). The script creates the user and directories, installs the
   binary, scripts, units and sshd block (`sshd -t` must pass, or the block is taken back out before any reload), installs the
   key if the file exists, enables the timers that apply, then starts or restarts `daybook`. Other options: `--flags-conf FILE`
   (alert settings) and `--dropin UNIT=FILE` (repeatable; a systemd drop-in for one of the installed units, for example an
   `OnFailure=` line that names an alert template of your own).
5. **Point the window at the server** in `settings.json`: `remote.name`, `remote.address` and, if they differ from the defaults,
   `remote.stream_user` (default `daybook`), `remote.stream_key`, `remote.known_hosts` and `remote.host_key_alias`.

Permissions: `/etc/daybook` root:daybook 0750; `daybook.conf` root:root 0644; `credentials` 0600 (systemd hands a copy to the
service through `LoadCredential=media:`, so the SSH-spawned relay cannot read it); `/var/lib/daybook` and `/run/daybook` 0700 daybook.
`daybook.conf`, `daybook-flags.conf` and `credentials` are never overwritten by a later run.

The Linux built-ins are neutral: the internet ping, the ping and traffic of the watching machine, the CIFS gate, the storage probes and the
Tailscale probe are off until `daybook.conf` sets their keys.

## Upgrade and rollback

Put the new binary here and run `install-daybook.sh` again. The binary goes in as `/usr/local/bin/daybook.new`, the current one is copied
to `daybook.prev`, then `mv daybook.new daybook` (atomic), and a running service is restarted. Unchanged files are left alone. To roll
back, as root: `cp -p /usr/local/bin/daybook.prev /usr/local/bin/daybook.new && mv /usr/local/bin/daybook.new /usr/local/bin/daybook && systemctl restart daybook`.
History written by a newer version stays in `/var/lib/daybook`.

## Media-app accounts (optional)

Fill `/etc/daybook/credentials` (the file starts with every value empty, so nothing is polled): per app a `*_URL` and its secret.
An app whose `*_URL` is empty is not polled. Give each app its own access used by nothing else (Jellyfin: an API key named `daybook`,
which is admin-equivalent, hence the root-only file; Navidrome and gonic: a non-admin user; Audiobookshelf: an API token, and its
`/api/users/online` endpoint needs an admin user). A wrong value shows as `media <app>: unavailable: ...` in the window's events and in
`health.json`. Restart `daybook` after editing.

## daybook-flags (server flags)

Every 5 min `daybook-flags` reads the mounted storage (`MOUNT_PATH` through `df`), the space file (`SPACE_FILE`, the JSON `daybook-space` writes; stale after
2 h), whether `daybook` is active and how old `/var/lib/daybook/health.json` is, the collector's own memory against `MemoryMax`, and
systemd's `NRestarts`. An alert is sent once when a check changes level (warn, crit, back to normal). State is kept in
`/var/lib/daybook-flags/state.json`. Settings are in `/etc/daybook/daybook-flags.conf` (`KEY=VALUE`; a wrong value falls back to its
default). The shipped file checks no storage and has no sender, so alerts are printed and kept by the journal. Any program can be the
sender: set `ALERT_CMD` to one path, called as `ALERT_CMD <info|warn|crit> <state> <title> <detail>` without a shell. `ALERT_NAME` is this
machine's name in the titles ("<name> monitoring: ..."; empty: the short host name). `LOOK_PREFIX`
goes in front of the command at the end of every alert (for example an `ssh ...` prefix). Try it without sending anything:
`python3 /usr/local/sbin/daybook-flags --dry-run`.

## Uninstall

As root, `bash uninstall-daybook.sh --dry-run`, read it, then run it without `--dry-run`. It stops and disables the units and timers,
removes the sshd block (`sshd -t`, then reload), the key, units, scripts, binary and `.prev`, `/var/lib/daybook` (all history),
`/var/lib/daybook-flags`, `/etc/daybook` and the user. It prints the manual steps: revoke the media-app accesses and delete the
window's key pair on the window machine. `--backup-list FILE` (repeatable) first looks every path up in that backup list and
changes nothing if one is referenced; a named file that does not exist refuses.

## Troubleshooting

- `systemctl status daybook --no-pager` and `journalctl -u daybook -n 50 --no-pager`: start errors (a bad `daybook.conf` line is named with its line number), probe errors.
- `cat /var/lib/daybook/health.json`: rewritten every 10 s. `t` and `seq` of the last frame (a stale `t` means the loop is stuck), `storeDropped`, `paused` (1-s history paused: less than 2 GB free), `mountState`, `media`, `selfCpu` (% of one core) and `selfRss` (bytes).
- `journalctl -u daybook-names -u daybook-space -n 20 --no-pager`: the helpers.
- `ls -l /run/daybook/stream.sock`: the relay's socket; it exists only while the service runs.
- If the window cannot connect, try its path by hand from the window machine: `ssh -i "$env:USERPROFILE\.ssh\daybook_stream" daybook@<server address>`. It must not ask for a password, and it runs the forced command, never a shell.

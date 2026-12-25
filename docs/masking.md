# Masking of command lines

A command line can hold a password. The collector replaces what looks like a secret with `[masked]` before it stores the
line, and before it sends the line to the window, unless you ask for the unmasked line of one process with **Reveal**.

**This is best effort.** The rules match common shapes, not every secret. A rule you add later does not change what was
stored before.

## The built-in rules

| Rule | What it masks |
|---|---|
| `flag-eq` | `--password=VALUE` and similar flags |
| `flag-sep` | `--password VALUE`: the word after the flag |
| `mysql-p` | `-pVALUE` after a MySQL or MariaDB client |
| `sshpass-p` | `-pVALUE` and `-p VALUE` for sshpass |
| `url-userinfo` | the password in `scheme://user:PASSWORD@host` |
| `auth-header` | `Authorization: Bearer`, `Basic` or `Token`, and its value |
| `bearer` | a `Bearer` value on its own |
| `key-value`, `key-value-dq`, `key-value-sq` | `NAME=VALUE`, plain or quoted, where the name ends in key, secret, token, password, passwd or pwd, or is auth |
| `json-pair` | JSON pairs named password, secret, token, api_key, access_token, client_secret or auth_token |
| `aws-key` | AWS access key IDs |
| `github-token` | GitHub tokens |

This prints the rules your collector uses:

```powershell
& 'C:\Program Files\usualsuspects\whodunit.exe' maskrules
```

## Where masked command lines are kept

- The history holds no command lines.
- A recording of 5 minutes, saved when the machine is in trouble, does hold them, masked. The recordings are in
  `C:\ProgramData\usualsuspects\daybook\flight`, on a server in `/var/lib/daybook/flight`: at most 50 files, kept 7 days.
- The window can show and copy the masked command line of a running process on this computer. **Reveal**, in the details of
  a process, shows and copies the unmasked line. It works for processes of ordinary user accounts, other people's included,
  not for system and service accounts. The unmasked line is not stored.

## Your own rules

On Windows, create `C:\ProgramData\usualsuspects\daybook\mask-extra.conf` from an elevated PowerShell 7 or editor. On a
server it is `/etc/daybook/mask-extra.conf`. One rule per line, with tabs between the three parts:

```text
name<TAB>description<TAB>pattern
```

- `#` starts a comment.
- The pattern is a regular expression in Go's syntax. If it has a group, only group 1 is masked, otherwise the whole
  match.
- Your rules add to the built-in ones and cannot switch them off.
- At most 32 rules, each pattern at most 256 bytes. A pattern that compiles to more than 2000 instructions, matches the
  empty string or matches `[masked]` is refused.
- A bad line is skipped and reported in `daybook.log`, without the pattern's text. The good lines still load.
- The pattern stays in the file. The name and the description are shown to anyone who can read the stream, so put no
  secret in them.

Restart the collector after a change; the command is in [collector-settings.md](collector-settings.md).

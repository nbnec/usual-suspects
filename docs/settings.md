# Settings of the window: `settings.json`

File: `%LOCALAPPDATA%\usualsuspects\settings.json`. It may not exist until the window has saved a setting. If it is missing,
create it yourself as UTF-8 JSON, with backslashes doubled as in the example below. Close the window before you edit the
file, because the window rewrites it as you use it.

| Key | Default | Meaning |
|---|---|---|
| `remote` | none | The optional server (an object, keys below). Without `name` and `address` there is no server tab and no ssh. |
| `remote.name` | none | The tab's heading and labels. Required; must not be blank. |
| `remote.address` | none | Host name or IP address for ssh. Required. Letters, digits, `.`, `:`, `-` only; may not start with `-`. |
| `remote.stream_user` | `daybook` | ssh user for the stream. Lower case, `[a-z_][a-z0-9_.-]*`. |
| `remote.stream_key` | `%USERPROFILE%\.ssh\daybook_stream` | Private key file. An absolute path without quotes or shell characters (`"'` `` ` `` `$;&\|<>()`). |
| `remote.known_hosts` | ssh's default | known_hosts file. Same path rules. |
| `remote.host_key_alias` | none | `HostKeyAlias` for the known_hosts lookup. Same rules as `address`. |
| `remote.admin_user` | `root` | Used only in the lines the window shows for you to copy (it never runs them). Same rules as `stream_user`. |
| `remote.admin_key` | none (no `-i`) | Key for those lines. Same path rules. |
| `monitor` | primary monitor | The monitor to open on: a device ID or friendly name, or part of one (case-insensitive). No match: the primary monitor. The **Display** panel (button at the right of the top bar on **This computer**) lists them. `usualsuspects.exe -panel <text>` does the same for one start and overrides this key. |
| `alerts_dir` | empty (off) | Folder where alerts of this computer are written, one small JSON file per raise or recovery, for an alert sender of your own to pick up. By default only Critical flags are sent; choose per flag in **Settings** > **Red flags & notifications**. |
| `alert_name` | the Windows computer name | This computer's name in alert titles: `<name> monitoring: ...`. |
| `os_notify` | `false` | Also show a Windows notification for each of those alerts while the window runs. |
| `action_log_days` | `30` (0 or less also means 30) | Days the log of process actions is kept. |
| `net.adapter` | the active adapter with a default gateway and the lowest IPv4 metric | Network adapter to chart. |
| `net.router` | that adapter's first IPv4 gateway | Router address to ping. Must be an IPv4 address; a host name is not resolved. |
| `net.ping2` | empty (off) | A second address to ping. Must be an IPv4 address. If it is outside your network, the pings leave your network. |
| `net.ping2_name` | `net.ping2` itself | Legend label for the second address. |
| `search` | `ddg` | Web search engine: `ddg`, `startpage`, `brave`, `searxng` or `custom`. Anything else falls back to `ddg`. |
| `search_url` | none | For `searxng`: the base address (`/search?q=%s` is appended). For `custom`: the full https address with exactly one `%s`, after the `?`. |
| `search_ok` | none | Search addresses you have approved. The window adds to it. |
| `protected` | none | Programs whose End dialog shows live activity. Managed in **Settings** > **Actions**. |
| `pipeline_dir` | empty (off) | Folder of a media-upload queue kept by private scripts that are not part of this repository, for the Network tab's **Media pipeline** view. Leave it empty. What the view reads and sends is in [trust-model.md](trust-model.md). |

The window writes these keys itself; change them in the window, not in the file: `window_sec`, `tables`, `tab`,
`remote_range`, `local_range`, `chart_lines`, `notes`, `proc`, `power_view`, `net_view`, `flags`, `side_panel_dp`,
`side_panel_collapsed`, and the display keys `font`, `weight`, `text_size`, `menu_font`, `menu_weight`, `menu_size`, `lines`,
`named_layers`, `stacks`, `crosshair`, `units`, `clock`, `reduce_motion`, `smooth_scroll`, `glass`, `hard_edges`.

Example, for a server called `box1`:

```json
{
  "remote": {
    "name": "box1",
    "address": "192.0.2.10",
    "known_hosts": "C:\\Users\\you\\.ssh\\server_known_hosts"
  }
}
```

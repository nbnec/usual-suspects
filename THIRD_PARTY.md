# Third-party notices

Usual Suspects is licensed under GPL-3.0-or-later (see `LICENSE`). It builds on the components below. Each one's licence is read
from the licence file shipped with that module (Go module cache) or font, and every one is compatible with GPL-3.0-or-later.
Where a module offers a choice of licences, Usual Suspects uses it under the permissive one named in the "Used under" column.

## Go modules

Four Go modules make up Usual Suspects. `constable` (the network collector) has no third-party dependencies.

### `window` (the window, `usualsuspects.exe`)

| Module | Version | Licence as the module states it | Used under |
|---|---|---|---|
| `gioui.org` | v0.10.3 | Unlicense OR MIT | MIT |
| `gioui.org/x` | v0.10.3 | Unlicense OR MIT | MIT |
| `gioui.org/shader` | v1.0.9 | Unlicense OR MIT | MIT |
| `github.com/go-text/typesetting` | v0.3.5 | Unlicense OR BSD-3-Clause | BSD-3-Clause |
| `golang.org/x/image` | v0.26.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/sys` | v0.39.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/net` | v0.48.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/text` | v0.32.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/exp` | v0.0.0-20250408133849-7e4ce0ab07d0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/exp/shiny` | v0.0.0-20250408133849-7e4ce0ab07d0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `git.wow.st/gmp/jni` | v0.0.0-20210610011705-34026c7e22d0 | BSD-3-Clause (Tailscale and AUTHORS) | BSD-3-Clause |
| `github.com/go-text/typesetting-utils` | v0.0.0-20260419141703-4ffe8874dabc | Unlicense OR BSD-3-Clause | BSD-3-Clause |
| `eliasnaur.com/font` | v0.0.0-20230308162249-dd43949cb42d | see below: BSD-3-Clause (its generator script), Apache-2.0 (Roboto fonts), SIL OFL 1.1 (Noto fonts) | Apache-2.0 and OFL-1.1 for the font data; BSD-3-Clause for the code |
| `github.com/go-ole/go-ole` | v1.2.6 | MIT | MIT |
| `github.com/godbus/dbus/v5` | v5.2.2 | BSD-2-Clause | BSD-2-Clause |

`eliasnaur.com/font` has a top-level `LICENSE` (BSD-3-Clause, The Go Authors, covering `roboto/gen.go`), `roboto/ttfs/LICENSE`
(Apache License 2.0, covering the Roboto TTF files) and `noto/OFL.txt` and `noto/emoji/color/OFL.txt` (SIL Open Font License 1.1, Google). The
only package of it that the window imports (through Gio's `widget` package) is `noto/emoji/color`, the Noto emoji font, under OFL-1.1.
Apache-2.0 and OFL-1.1 are both compatible with GPL-3.0-or-later (Apache-2.0 is compatible with GPL version 3, not version 2).

Gio is dual-licensed "Unlicense OR MIT": its `LICENSE` file says so in its own words ("SPDX-License-Identifier: Unlicense OR
MIT") and reproduces both texts. The window builds Gio from an in-repo copy, `third_party/gioui.org/` (v0.10.3 with its
`LICENSE`, through a `replace` in `window/go.mod`), modified by Usual Suspects: every change is listed, with its lines, in
`third_party/gioui.org/README.usualsuspects.md` (two so far, both opt-in: a transparent clear for the Windows Acrylic backdrop and whole-pixel glyph positions).
The `ui` module still builds against the published `gioui.org` v0.10.3. go-text/typesetting is likewise "Unlicense OR BSD-3-Clause".

### `ui` (the theme and the chart drawing, built into the window)

Its modules are a subset of the window's, at the same versions and licences as in the table above: `gioui.org` v0.10.3,
`github.com/go-text/typesetting` v0.3.5, `golang.org/x/image` v0.26.0 and `golang.org/x/text` v0.32.0.

### `daybook` (the host monitor, `daybook.exe`, `whodunit.exe`, and the Linux `daybook`)

| Module | Version | Licence as the module states it | Used under |
|---|---|---|---|
| `golang.org/x/net` | v0.48.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |
| `golang.org/x/sys` | v0.39.0 | BSD-3-Clause (The Go Authors) | BSD-3-Clause |

### `constable` (`constable.exe`)

No third-party modules.

## Bundled fonts

Six font families are bundled in `ui/theme/fonts/`, each with its licence text next to it. All are under the SIL Open
Font License 1.1 (OFL-1.1), which allows bundling and redistribution with software under any licence, GPL included, as long as the
fonts are not sold on their own. The font files are not renamed or modified.

| Family | Files | Copyright holder as the licence file states it | Licence file |
|---|---|---|---|
| Cascadia Mono | `CascadiaMono-Regular.ttf` | Microsoft Corporation | `OFL-CascadiaMono.txt` |
| IBM Plex Mono | `IBMPlexMono-Regular.ttf` | IBM Corp. | `OFL-IBMPlex.txt` |
| IBM Plex Sans | `IBMPlexSans-Light.ttf`, `IBMPlexSans-Regular.ttf` | IBM Corp. | `OFL-IBMPlex.txt` |
| Noto Sans | `NotoSans-Light.ttf`, `NotoSans-Regular.ttf` | The Noto Project Authors | `OFL-NotoSans.txt` |
| Roboto | `Roboto-Light.ttf`, `Roboto-Regular.ttf` | The Roboto Project Authors | `OFL-Roboto.txt` |
| Roboto Mono | `RobotoMono-Regular.ttf` | The Roboto Mono Project Authors | `OFL-RobotoMono.txt` |

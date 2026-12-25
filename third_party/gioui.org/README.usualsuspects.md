# Gio v0.10.3, as Usual Suspects builds it

This folder is a copy of the Gio module `gioui.org` at **v0.10.3** (from the Go module cache, `gioui.org@v0.10.3`, all
311 files, nothing left out). `window/go.mod` uses it in place of the published module:

    replace gioui.org => ../third_party/gioui.org

Every file is byte-identical to the published module except the lines listed below. Gio's licence (`LICENSE`,
"Unlicense OR MIT") covers the copy and the patches; Usual Suspects uses it under MIT (see `THIRD_PARTY.md`).

To check the copy: `git diff --no-index <GOMODCACHE>\gioui.org@v0.10.3 third_party\gioui.org` shows only the patched lines
and this README.

## Patches

Each patch is opt-in: with its switch at its zero value, Gio behaves exactly as published.

| # | File | Lines | Change | Switch | Why |
|---|---|---|---|---|---|
| 1 | `app/window.go` | 12, 34, 218–219 | Imports `sync/atomic`; adds `var TransparentClear atomic.Bool`; in `(*Window).frame`, clears the frame to transparent (`color.NRGBA{}`) instead of opaque white while it is set. | `app.TransparentClear` (false: the white clear) | Lets a Windows DWM system backdrop (Acrylic) show through the window's own translucent fill (`window/backdrop.go`). |
| 2 | `text/lru.go`, `text/shaper.go` | lru.go 95; shaper.go 556–563 | Adds `var WholePixelGlyphs atomic.Bool` (in `lru.go`, which already imports `sync/atomic`); in `(*Shaper).NextGlyph`, right after the line-break flag is set and while the switch is on, rounds the glyph's pen position `X` to a whole pixel and sets `Advance` so that `X + Advance` is the next glyph's rounded `X` (the line's last glyph keeps its exact, unrounded end, so line and label widths do not change). The pen position is rounded, not each advance, so no error accumulates along a line; `Shape`, `Bitmaps`, `widget.Label` bounds and the `widget.Editor` caret all read these fields, so painted glyphs, label widths and caret positions agree. Line breaking and truncation (in `gotext.go`) are untouched. | `text.WholePixelGlyphs` (false: glyphs at Gio's fractional positions) | Each glyph's left edge on a whole pixel instead of a fractional one (text is unhinted and grey-antialiased); the window sets it in an `init` in `window/main.go`, so the window, its `-shot` renders and its tests all draw with it. Not covered: multi-line editors (the hard-newline caret can be up to 0.5 px off); Usual Suspects' editors are single-line. |

To move to a newer Gio: copy the new module version here, re-apply each patch above, and update the version, the line
numbers and `THIRD_PARTY.md`.

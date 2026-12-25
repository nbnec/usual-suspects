// Package chart holds Usual Suspects' pure chart maths and drawing leaves: the shared time axis with its per-column
// envelopes, and the rectangles, curves, fills, y ticks and heat colours the window's charts are drawn with. It has no
// Windows-only imports (no gioui.org/app, no golang.org/x/sys/windows; TestNoWindowsOnlyImports) and decodes no frames:
// callers pass values, the package writes ops.
package chart

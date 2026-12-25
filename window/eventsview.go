package main

import (
	"fmt"
	"image"
	"slices"
	"strings"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"usualsuspects/ui/chart"
)

// eventsView is a host's Events view (lvEvents): every event on the axis (T0..T1, a zoom included), by kind and text,
// newest first. It offers Copy only.
type eventsView struct {
	kindDD dropdown
	kind   string // the kind picked; "" for all kinds
	filter widget.Editor
	list   widget.List
	key    evKey         // what rows, kinds and total were filtered for
	rows   []serverEvent // in range and matching, newest first
	kinds  []string      // the kinds in range, sorted, and the picked one
	total  int           // events in range
	passes int           // filter passes made (tests: one per key change)
	tags   map[serverEvent]*int
	lines  []string // this frame's text: the count line, the note, the rows laid out (tests)
	rowH   []int    // the heights of the rows laid out this frame (tests)
	bodyH  int      // the view's height this frame: what the header, flag line and zoom strip leave (tests)
}

type evKey struct {
	ver, t0, t1    int64
	kind, text, tf string
}

// evFilter is the events of evs (sorted by T) with t0 ≤ T ≤ t1: those of kind ("" any) that matchAny text over the time
// as shown (at), the kind and the text, newest first; the kinds in range, sorted, with kind kept; and how many are in range.
func evFilter(evs []serverEvent, t0, t1 int64, kind, text string, at func(int64) string) (rows []serverEvent, kinds []string, total int) {
	seen := map[string]bool{}
	if kind != "" {
		seen[kind] = true
	}
	for _, e := range slices.Backward(evs) {
		if e.T > t1 {
			continue
		}
		if e.T < t0 {
			break
		}
		total++
		seen[e.Kind] = true
		if (kind == "" || e.Kind == kind) && matchAny(text, at(e.T), e.Kind, e.Text) {
			rows = append(rows, e)
		}
	}
	for k := range seen {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	return rows, kinds, total
}

// evCount is "n events", singular for one: counts pluralise on the total.
func evCount(n int) string {
	if n == 1 {
		return "1 event"
	}
	return fmt.Sprintf("%d events", n)
}

// rangeText names the axis span: "Mon 14:05 – 15:05", the end with its own day when it falls on another.
func (u *ui) rangeText(t0, t1 int64) string {
	a, b, f := time.Unix(t0, 0), time.Unix(t1, 0), "Mon "+u.clock(false)
	end := b.Format(u.clock(false))
	if a.Format(time.DateOnly) != b.Format(time.DateOnly) {
		end = b.Format(f)
	}
	return a.Format(f) + " – " + end
}

// eventsBody is the Events view, in place of the charts and the side panel.
func (u *ui) eventsBody(gtx layout.Context) layout.Dimensions {
	s := u.sv
	v := &s.ev
	s.hoverX, s.pressing = -1, false // no chart is under the pointer here

	for { // Ctrl+Backspace, as in the process filter (procview.go)
		ev, ok := gtx.Event(key.Filter{Focus: &v.filter, Name: key.NameDeleteBackward, Required: key.ModCtrl})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			from, to := v.filter.Selection()
			txt, c := deleteWordBack(v.filter.Text(), from, to)
			v.filter.SetText(txt)
			v.filter.SetCaret(c, c)
		}
	}
	for { // this frame's keystrokes first, so the list follows the box in the same frame
		if _, ok := v.filter.Update(gtx); !ok {
			break
		}
	}
	tf := "Mon " + u.clock(true)
	if k := (evKey{s.dataVer, s.axis.T0, s.axis.T1, v.kind, strings.TrimSpace(v.filter.Text()), tf}); k != v.key {
		v.key, v.passes = k, v.passes+1
		v.rows, v.kinds, v.total = evFilter(s.data.Events, k.t0, k.t1, k.kind, k.text, func(t int64) string { return time.Unix(t, 0).Format(tf) })
	}
	v.lines, v.rowH = v.lines[:0], v.rowH[:0]
	v.bodyH = gtx.Constraints.Max.Y
	count := fmt.Sprintf("%s, %s", evCount(v.total), u.rangeText(s.axis.T0, s.axis.T1))
	if v.key.kind != "" || v.key.text != "" {
		count = fmt.Sprintf("%d of %s", len(v.rows), count)
	}
	v.lines = append(v.lines, count)
	note := ""
	if l := s.flagLog; l != nil && s.axis.T0 < l.start.Unix() {
		note = "Flag events since " + l.start.Format("Mon "+u.clock(false))
		v.lines = append(v.lines, note)
	}
	empty := ""
	if v.total == 0 {
		empty = "No events in this range."
	} else if len(v.rows) == 0 {
		empty = "No events match the filter."
	}
	if empty != "" {
		v.lines = append(v.lines, empty)
	}
	items := append([]string{"All kinds"}, v.kinds...)
	sel := slices.Index(v.kinds, v.kind) + 1
	v.filter.SingleLine = true
	v.list.Axis = layout.Vertical
	prev := v.tags
	v.tags = make(map[serverEvent]*int, len(prev))
	row := func(gtx layout.Context, i int) layout.Dimensions {
		e := v.rows[i]
		tag := prev[e]
		if tag == nil {
			tag = new(int)
		}
		v.tags[e] = tag
		head := time.Unix(e.T, 0).Format(tf)
		menuOpener(gtx, tag, func(at image.Point) {
			u.openMenu(at, head+"  "+e.Kind, []menuItem{{Label: "Copy event text", Do: func() {
				s.proc.pm.copy = func() (string, string) { return "Event text", e.Text } // private: a text can carry a command line
			}}}, tag)
		})
		d := layout.Inset{Top: 2, Bottom: 2, Left: 4, Right: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			col := func(sp unit.Sp, w layout.Widget) layout.FlexChild {
				return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = gtx.Sp(sp) // a floor, so the columns line up; a longer kind widens its row
					return w(gtx)
				})
			}
			return layout.Flex{}.Layout(gtx,
				col(110, func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, head, u.tok.Text2, bodySp) }),
				col(130, func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, e.Kind, ColourFor(e.Kind), bodySp) }),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					return wrapLabel(u.th, gtx, e.Text, u.tok.Text1, bodySp, 0)
				}))
		})
		if gtx.Focused(tag) {
			chart.InnerStroke(gtx.Ops, image.Rectangle{Max: d.Size}, 0, gtx.Dp(1), u.tok.Series[0])
		}
		defer clip.Rect{Max: d.Size}.Push(gtx.Ops).Pop()
		event.Op(gtx.Ops, tag)
		v.lines, v.rowH = append(v.lines, head+"  "+e.Kind+"  "+e.Text), append(v.rowH, d.Size.Y)
		return d
	}
	return layout.Inset{Left: 8, Right: 8, Top: 4}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		ch := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						d, n := u.dropdown(gtx, &v.kindDD, items, sel)
						if n != sel {
							v.kind = ""
							if n > 0 {
								v.kind = items[n]
							}
							gtx.Execute(op.InvalidateCmd{}) // filtered before this pick: the next frame shows it
						}
						return d
					}),
					layout.Rigid(layout.Spacer{Width: 8}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(320))
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						ed := material.Editor(u.mth, &v.filter, "Filter events")
						ed.TextSize = u.isp(bodySp)
						return widget.Border{Color: u.tok.Text2, Width: 1}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return layout.UniformInset(3).Layout(gtx, ed.Layout)
						})
					}),
					layout.Rigid(layout.Spacer{Width: 12}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return label(u.th, gtx, viewQuestions[lvEvents], u.tok.Text1, bodySp)
					}))
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: 4, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, count, u.tok.Text2, bodySp) })
			}),
		}
		if note != "" {
			ch = append(ch, layout.Rigid(func(gtx layout.Context) layout.Dimensions { return label(u.th, gtx, note, u.tok.Text2, 11) }))
		}
		ch = append(ch, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if empty != "" {
				return label(u.th, gtx, empty, u.tok.Text2, bodySp)
			}
			return material.List(u.th, &v.list).Layout(gtx, len(v.rows), row)
		}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, ch...)
	})
}

// remoteViewOn: whether the remote's View dropdown shows view v while lview shows; Charts (lvOverview) is shown on the
// chart views only.
func remoteViewOn(lview, v int) bool { return lview == v || v == lvOverview && lview < lvProcs }

// pickView applies -view name to the host tabs: a local view by its name; Overview, Processes and Events on the remote
// too; Commands on the remote only.
func pickView(remote, local *srvTab, name string) {
	if i := slices.IndexFunc(viewNames[:], func(n string) bool { return strings.EqualFold(n, name) }); i >= 0 {
		local.lview = i
		if i == lvOverview || i == lvProcs || i == lvEvents { // the remote's views shared with this computer
			remote.lview = i
		}
	}
	if strings.EqualFold(name, "commands") {
		remote.lview = lvCommands
	}
}

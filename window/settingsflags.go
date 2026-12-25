// The Settings tab's Red flags & notifications section: per flag id a switch, a notification choice and,
// where the id has thresholds, its Warning and Critical values; then the quiet hours.
package main

import (
	"image/color"
	"maps"
	"slices"
	"strings"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
)

type flagRow struct {
	on         widget.Bool
	notify     dropdown
	warn, crit numberField
}

var flagNames = map[string]string{"commit": "Memory commit", "hardfaults": "Hard faults", "disk": "Disk free",
	"collector": "Collector not live", "throttle": "Throttling", "job": "Job runs long", "offline": "No internet",
	"mount": "Mounted storage free", "space": "Space file free", "root": "Remote root free"}

var flagUnits = map[string]string{"commit": "% of limit", "disk": "% free", "mount": "% free", "space": "% free",
	"root": "GB free", "collector": "s", "job": "× median"}

// flagNotifyVals are the notification choices of id. Unset ("") sends a Critical to the alerts folder and nothing
// else (notifyChannel), so it is its own choice where the id can raise a Critical; elsewhere it reads as none.
func flagNotifyVals(id string) []string {
	if flagThr[id].crit {
		return []string{"", "none", "folder"}
	}
	return []string{"none", "folder"}
}

var flagNotifyLabels = map[string]string{"": "Critical only", "none": "None", "folder": "Alert folder"}

// editFlags applies edit to a deep copy of the flag settings (evalFlags reads the saved maps and slice off this
// goroutine) and saves the result whole. A value validFlagSettings would drop or change saves nothing: its note is
// returned.
func (u *ui) editFlags(edit func(*flagSettings)) string {
	f := u.settings.Flags // the UI goroutine is the only writer: reading here needs no lock
	f.Off = slices.Clone(f.Off)
	f.Warn, f.Crit, f.Notify = maps.Clone(f.Warn), maps.Clone(f.Crit), maps.Clone(f.Notify)
	if f.Warn == nil {
		f.Warn = map[string]float64{}
	}
	if f.Crit == nil {
		f.Crit = map[string]float64{}
	}
	if f.Notify == nil {
		f.Notify = map[string]string{}
	}
	edit(&f)
	v, notes := validFlagSettings(f)
	if len(notes) > 0 {
		return notes[0]
	}
	u.settings.set(func(st *settings) { st.Flags = v })
	return ""
}

// seedFlags shows the saved flag settings in the section's fields.
func (u *ui) seedFlags() {
	s, fs := &u.stg, u.settings.Flags
	if s.flags == nil {
		s.flags = make([]flagRow, len(flagBases))
	}
	for i, id := range flagBases {
		r, sp := &s.flags[i], flagThr[id]
		r.warn.min, r.warn.max, r.crit.min, r.crit.max = 0, sp.max, 0, sp.max
		r.warn.set(flagPick(fs.Warn, id, sp.warn))
		r.crit.set(flagPick(fs.Crit, id, sp.cr))
	}
	s.quiet.set(fs.Quiet)
	s.quietErr = ""
}

// flagsSection lays the section out through settingsRows' add (one call per line, so Tab scrolls each line into
// view); room is the px from the current line's top to the body's bottom, for the dropdowns.
func (u *ui) flagsSection(add func(unit.Dp, layout.Widget), text func(string, color.NRGBA) layout.Widget, room func() int) {
	s := &u.stg
	fs := u.settings.Flags
	add(6, text("Notifications go to the alerts folder (Optional views) and, if switched on below, to Windows.", u.tok.Text2))
	for i, id := range flagBases {
		r, sp := &s.flags[i], flagThr[id]
		add(10, func(gtx layout.Context) layout.Dimensions {
			r.on.Value = !fs.off(id)
			if r.on.Update(gtx) {
				on := r.on.Value
				u.editFlags(func(f *flagSettings) {
					f.Off = slices.DeleteFunc(f.Off, func(o string) bool { return o == id })
					if !on {
						f.Off = append(f.Off, id)
					}
				})
			}
			vals := flagNotifyVals(id)
			cur, ok := fs.Notify[id]
			if !ok && !sp.crit {
				cur = "none"
			}
			sel := max(slices.Index(vals, cur), 0)
			labels := make([]string, len(vals))
			for j, v := range vals {
				labels[j] = flagNotifyLabels[v]
			}
			s.tags = append(s.tags, &r.on, &r.notify.btn) // visual order: the switch, then the choice at the right
			r.notify.room = room()
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					w := gtx.Constraints.Max.X
					gtx.Constraints.Min.X = 0 // the switch takes clicks on itself and its label only, not the gap to Notify
					d := u.toggle(gtx, &r.on, flagNames[id])
					d.Size.X = w
					return d
				}),
				layout.Rigid(text("Notify", u.tok.Text2)),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = gtx.Dp(150)
					d, n := u.dropdown(gtx, &r.notify, labels, sel)
					if n != sel {
						u.editFlags(func(f *flagSettings) {
							if vals[n] == "" {
								delete(f.Notify, id)
							} else {
								f.Notify[id] = vals[n]
							}
						})
					}
					return d
				}))
		})
		if sp.max == 0 { // hardfaults, throttle, offline: no thresholds
			continue
		}
		// field is one threshold: a refused value keeps its text with the note, and the saved value stays. A save shows
		// the saved pair in the other field too, which drops its older refused text and note.
		field := func(f *numberField, m func(*flagSettings) map[string]float64, def float64) layout.Widget {
			return func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(150), gtx.Dp(150)
				d, v, ok := u.numberInput(gtx, f, flagUnits[id])
				if ok {
					if note := u.editFlags(func(fs *flagSettings) { m(fs)[id] = v }); note != "" {
						f.val, f.err = flagPick(m(&u.settings.Flags), id, def), note
					} else { // set skips the focused field
						r.warn.set(flagPick(u.settings.Flags.Warn, id, sp.warn))
						r.crit.set(flagPick(u.settings.Flags.Crit, id, sp.cr))
					}
				}
				return d
			}
		}
		add(4, func(gtx layout.Context) layout.Dimensions {
			s.tags = append(s.tags, &r.warn.ed)
			ch := []layout.FlexChild{
				layout.Rigid(layout.Spacer{Width: 44}.Layout), // under the label, past the switch
				layout.Rigid(text("Warning", u.tok.Text2)),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(field(&r.warn, func(f *flagSettings) map[string]float64 { return f.Warn }, sp.warn)),
			}
			if sp.crit {
				s.tags = append(s.tags, &r.crit.ed)
				ch = append(ch, layout.Rigid(layout.Spacer{Width: 24}.Layout), layout.Rigid(text("Critical", u.tok.Text2)),
					layout.Rigid(layout.Spacer{Width: 8}.Layout),
					layout.Rigid(field(&r.crit, func(f *flagSettings) map[string]float64 { return f.Crit }, sp.cr)))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, ch...)
		})
		for _, f := range []*numberField{&r.warn, &r.crit} {
			if f.err != "" { // under the line at full width: the fields are too narrow for it
				add(2, text(f.err, u.tok.Crit))
			}
		}
	}
	add(14, func(gtx layout.Context) layout.Dimensions {
		s.tags = append(s.tags, &s.quiet.ed)
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(text("Quiet hours, HH:MM-HH:MM (Critical is still sent)", u.tok.Text1)),
			layout.Rigid(layout.Spacer{Width: 16}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(160), gtx.Dp(160)
				d, v, ok := u.textField(gtx, &s.quiet, "off")
				if ok { // a refused text stays the field's last value: retyping it keeps the note, any other text is judged
					s.quietErr = u.editFlags(func(f *flagSettings) { f.Quiet = strings.TrimSpace(v) })
				}
				return d
			}))
	})
	if s.quietErr != "" {
		add(2, text(s.quietErr, u.tok.Crit))
	}
	add(10, func(gtx layout.Context) layout.Dimensions {
		s.osNote.Value = u.settings.OSNotify
		if s.osNote.Update(gtx) {
			u.setOSNotify(s.osNote.Value)
		}
		s.tags = append(s.tags, &s.osNote)
		return u.toggle(gtx, &s.osNote, "Also show a Windows notification while Usual Suspects is open")
	})
	add(2, text("Shown as a Windows notification that stays in the notification centre.", u.tok.Text2)) // one line each: ctlText cuts
	add(2, text("If Windows notifications are off for Usual Suspects, nothing is shown.", u.tok.Text2))
}

// Web search and file location: a search sends only the program's friendly name and company to the engine
// chosen in Settings › General, and the first search with each template shows the exact address and asks. Opening an
// address or a file's folder runs off the UI goroutine; a failure shows as a toast.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"gioui.org/layout"
	"gioui.org/widget/material"
)

var (
	searchKeys  = [...]string{"ddg", "startpage", "brave", "searxng", "custom"}
	searchNames = [...]string{"DuckDuckGo", "Startpage", "Brave Search", "SearXNG", "Custom"}
)

// browse opens an https address in the default browser and showFile selects a file in Explorer (seams: tests open nothing).
var browse, showFile = shellOpen, shellSelect

// searchTemplate is the engine's address template; base is the SearXNG address or the custom template.
func searchTemplate(engine, base string) (string, error) {
	switch engine {
	case "", "ddg":
		return "https://duckduckgo.com/?q=%s", nil
	case "startpage":
		return "https://www.startpage.com/sp/search?query=%s", nil
	case "brave":
		return "https://search.brave.com/search?q=%s", nil
	case "searxng":
		return checkTemplate(strings.TrimRight(strings.TrimSpace(base), "/") + "/search?q=%s")
	case "custom":
		return checkTemplate(strings.TrimSpace(base))
	}
	return "", fmt.Errorf("unknown search engine %q", engine)
}

func checkTemplate(t string) (string, error) {
	if strings.Count(t, "%s") != 1 {
		return "", errors.New("the address needs exactly one %s")
	}
	i, q, h := strings.Index(t, "%s"), strings.Index(t, "?"), strings.Index(t, "#")
	if q < 0 || i < q || h >= 0 && h < i {
		return "", errors.New("the %s must be in the query, after ?")
	}
	if err := httpsOnly(strings.Replace(t, "%s", "x", 1)); err != nil {
		return "", err
	}
	return t, nil
}

// httpsOnly refuses anything but an https address, and spaces, quotes, angle brackets and control characters, which
// url.Parse accepts but ShellExecuteExW would hand on verbatim into the browser's command line.
func httpsOnly(s string) error {
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || strings.ContainsRune(` "<>`, r) }) {
		return errors.New("the address has a space, quote, < > or control character")
	}
	if p, err := url.Parse(s); err != nil || p.Scheme != "https" || p.Host == "" {
		return errors.New("needs an https address")
	}
	return nil
}

// searchURL puts the friendly name and company, and nothing else, into the template's one %s.
func searchURL(tmpl, name, company string) string {
	return strings.Replace(tmpl, "%s", url.QueryEscape(strings.TrimSpace(name+" "+company)), 1)
}

// openURL opens an https address in the default browser. It blocks: call it through shellJob.
func openURL(u string) error {
	if err := httpsOnly(u); err != nil {
		return err
	}
	return browse(u)
}

// openFileLocation opens the folder of the file at the drive-letter path p with the file selected. Relative, network
// and device paths are refused (openablePath): Explorer would reach out to a host. It blocks: call it through shellJob.
func openFileLocation(p string) error {
	if !openablePath(p) {
		return errors.New("only a full drive-letter path is opened")
	}
	return showFile(p)
}

// shellState is the web search's approval dialog and the shell calls' failures.
type shellState struct {
	mdl       modal
	tmpl, url string      // the template and the exact address the dialog shows
	errs      chan string // a failed shell call's toast text
}

// shellJob runs f (a shell call: it can block on COM or the browser) off the UI goroutine; a failure becomes a toast
// "what: reason" on the next frame.
func (u *ui) shellJob(what string, f func() error) {
	if u.sh.errs == nil {
		u.sh.errs = make(chan string, 4)
	}
	ch, wake := u.sh.errs, u.invalidate
	go func() {
		if err := f(); err != nil {
			select {
			case ch <- what + ": " + err.Error():
			default: // four failures already wait: one toast shows anyway
			}
			if wake != nil {
				wake()
			}
		}
	}()
}

// searchWeb searches the web for a program. A template the user has not approved asks first, showing the address.
func (u *ui) searchWeb(name, company string) {
	st := u.settings
	tmpl, err := searchTemplate(st.Search, st.SearchURL)
	if err != nil {
		u.toast("Web search: " + err.Error())
		return
	}
	link := searchURL(tmpl, name, company)
	if slices.Contains(st.SearchOK, tmpl) {
		u.shellJob("Web search", func() error { return openURL(link) })
		return
	}
	u.sh.tmpl, u.sh.url = tmpl, link
	u.openModalW(&u.sh.mdl, "Search the web", func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.mth, "Opens this address in your browser. It carries only the program's name and company. "+
					"Search approves it: later searches with it open at once.")
				l.Color = u.tok.Text2
				return l.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: 8}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.mth, link)
				l.Color = u.tok.Text1
				return l.Layout(gtx)
			}))
	}, []string{"Cancel", "Search"}, 0, 1)
}

// shellTake runs an approved search and toasts a failed shell call; ui.layout calls it after the modal layer.
func (u *ui) shellTake() {
	if btn, done := u.modalResult(&u.sh.mdl); done && btn == 1 {
		tmpl, link := u.sh.tmpl, u.sh.url
		if !slices.Contains(u.settings.SearchOK, tmpl) {
			u.settings.set(func(st *settings) { st.SearchOK = append(st.SearchOK, tmpl) })
		}
		u.shellJob("Web search", func() error { return openURL(link) })
	}
	select {
	case msg := <-u.sh.errs: // a nil channel (no job yet) never delivers
		u.toast(msg)
	default:
	}
}

// validSearch resets an unknown engine to the default.
func validSearch(s *settings) []string {
	if s.Search == "" || slices.Contains(searchKeys[:], s.Search) {
		return nil
	}
	n := fmt.Sprintf("search %q is not one of %s; using ddg", s.Search, strings.Join(searchKeys[:], ", "))
	s.Search = ""
	return []string{n}
}

// keepStrings drops the elements of the top-level list key in the settings file b that are not strings, with a note
// each, so one bad element never costs the whole list; b comes back unchanged when nothing is dropped.
func keepStrings(b []byte, key string) ([]byte, []string) {
	var top map[string]json.RawMessage
	var list []json.RawMessage
	if json.Unmarshal(b, &top) != nil || json.Unmarshal(top[key], &list) != nil {
		return b, nil // torn, no such key or not a list: the loader handles it
	}
	keep, notes := []string{}, []string(nil)
	for i, e := range list {
		var s string
		if json.Unmarshal(e, &s) != nil {
			notes = append(notes, fmt.Sprintf("%s[%d] is %.40s, not a string; dropped", key, i, e))
			continue
		}
		keep = append(keep, s)
	}
	if notes == nil {
		return b, nil
	}
	top[key], _ = json.Marshal(keep)
	nb, err := json.Marshal(top)
	if err != nil {
		return b, nil
	}
	return nb, notes
}

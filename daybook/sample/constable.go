package sample

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	constableTop   = 20
	constableStale = 10 * time.Second
	constableTries = 3 // failed reads in a row before one is reported
)

// ConstableReader reads constable.exe's constable.json. The file holds only the last
// 250 ms bucket, rewritten every 2 s, so per-program rates are a 1-in-8 sample.
type ConstableReader struct {
	Path string

	readFile func(string) ([]byte, error) // nil: os.ReadFile; tests fake it
	mtime    time.Time
	cached   []NetProg
	at       int64
	parses   int
	fails    int // failed reads in a row
}

// Read stats the file every call and re-parses only when its mtime changed.
// A missing or stale (> 10 s) file yields nothing and no error. constable replaces the file every 2 s, and a read that
// meets the replacement fails ("being used by another process"): the last result stands and the next call tries again,
// so nothing waits here. Only constableTries failures in a row are an error.
func (n *ConstableReader) Read(now time.Time) ([]NetProg, int64, error) {
	fi, err := os.Stat(n.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if now.Sub(fi.ModTime()) > constableStale {
		return nil, 0, nil
	}
	if !fi.ModTime().Equal(n.mtime) {
		read := n.readFile
		if read == nil {
			read = os.ReadFile
		}
		b, err := read(n.Path)
		if err != nil {
			if n.fails++; n.fails < constableTries {
				return n.cached, n.at, nil
			}
			return nil, 0, err
		}
		n.mtime, n.fails = fi.ModTime(), 0
		n.cached, n.at = nil, 0 // a bad file must not leave the previous result behind
		n.parses++
		var pk struct {
			T float64               `json:"t"`
			P map[string][4]float64 `json:"p"`
		}
		if err := json.Unmarshal(b, &pk); err != nil {
			return nil, 0, err // reported once; unchanged mtime then returns empty
		}
		n.cached, n.at = constableTopN(pk.P), int64(pk.T)
	}
	return n.cached, n.at, nil
}

// constableTopN sums same-name programs, keeps the top 20 by Up+Down and folds the rest into "other".
func constableTopN(p map[string][4]float64) []NetProg {
	by := map[string]*NetProg{}
	for path, v := range p {
		name := constableName(path)
		e := by[name]
		if e == nil {
			e = &NetProg{Name: name}
			by[name] = e
		}
		e.Up += v[0]
		e.Down += v[1]
	}
	all := make([]NetProg, 0, len(by))
	for _, e := range by {
		all = append(all, *e)
	}
	slices.SortFunc(all, func(a, b NetProg) int {
		return cmp.Or(cmp.Compare(b.Up+b.Down, a.Up+a.Down), cmp.Compare(a.Name, b.Name))
	})
	if len(all) <= constableTop {
		return all
	}
	other := NetProg{Name: "other"}
	for _, e := range all[constableTop:] {
		other.Up += e.Up
		other.Down += e.Down
	}
	return append(all[:constableTop], other)
}

func constableName(path string) string {
	if strings.HasPrefix(path, "pid ") && strings.HasSuffix(path, "(exited)") {
		return "exited"
	}
	// Paths are lower-case Windows paths; split by hand so this also runs on Linux.
	base := path[strings.LastIndexAny(path, `\/`)+1:]
	return strings.TrimSuffix(base, ".exe")
}

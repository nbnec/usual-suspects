package sample

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type MediaConfig struct {
	JellyfinURL, JellyfinKey                   string
	NavidromeURL, NavidromeUser, NavidromePass string
	GonicURL, GonicUser, GonicPass             string
	ABSURL, ABSToken                           string
}

// LoadMediaConfig reads key=value lines; unknown keys are ignored.
func LoadMediaConfig(path string) (MediaConfig, error) {
	var c MediaConfig
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	dst := map[string]*string{
		"JELLYFIN_URL": &c.JellyfinURL, "JELLYFIN_KEY": &c.JellyfinKey,
		"NAVIDROME_URL": &c.NavidromeURL, "NAVIDROME_USER": &c.NavidromeUser, "NAVIDROME_PASS": &c.NavidromePass,
		"GONIC_URL": &c.GonicURL, "GONIC_USER": &c.GonicUser, "GONIC_PASS": &c.GonicPass,
		"ABS_URL": &c.ABSURL, "ABS_TOKEN": &c.ABSToken,
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if p := dst[strings.TrimSpace(k)]; ok && p != nil {
			*p = strings.TrimSpace(v)
		}
	}
	return c, sc.Err()
}

type seenEntry struct {
	item  string
	start int64
}

// MediaPoller polls the media apps; it remembers Jellyfin sessions because Jellyfin reports no start time.
// Not safe for concurrent Poll calls.
type MediaPoller struct {
	cfg     MediaConfig
	client  *http.Client
	timeout time.Duration
	seen    map[string]seenEntry
	// CountOnly strips User, Title and Client from Jellyfin sessions at ingest and gives each an opaque Key.
	CountOnly bool
	keys      map[string]string // Jellyfin session Id -> "sN"; rebuilt each poll, so ended sessions are dropped
	keyN      int
	// ABS lists names only for socket-connected users; others are looked up in /api/users (admin), cached.
	absNames   map[string]string
	absNamesAt time.Time
}

func NewMediaPoller(cfg MediaConfig, client *http.Client) *MediaPoller {
	if client == nil {
		client = &http.Client{}
	}
	return &MediaPoller{cfg: cfg, client: client, timeout: 3 * time.Second, seen: map[string]seenEntry{}}
}

// Poll returns sessions (sorted) and app -> "ok" | "unavailable: <reason>". Unconfigured apps are omitted.
func (m *MediaPoller) Poll(ctx context.Context, now time.Time) ([]Session, map[string]string) {
	type job struct {
		app string
		run func(context.Context) ([]Session, error)
	}
	c := m.cfg
	var jobs []job
	if c.JellyfinURL != "" {
		jobs = append(jobs, job{"jellyfin", func(x context.Context) ([]Session, error) { return m.jellyfin(x, now) }})
	}
	if c.NavidromeURL != "" {
		jobs = append(jobs, job{"navidrome", func(x context.Context) ([]Session, error) {
			return m.subsonic(x, now, "navidrome", c.NavidromeURL, c.NavidromeUser, c.NavidromePass)
		}})
	}
	if c.GonicURL != "" {
		jobs = append(jobs, job{"gonic", func(x context.Context) ([]Session, error) {
			return m.subsonic(x, now, "gonic", c.GonicURL, c.GonicUser, c.GonicPass)
		}})
	}
	if c.ABSURL != "" {
		jobs = append(jobs, job{"audiobookshelf", m.abs})
	}
	type res struct {
		s   []Session
		err error
	}
	out := make([]res, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x, cancel := context.WithTimeout(ctx, m.timeout)
			defer cancel()
			out[i].s, out[i].err = j.run(x)
		}()
	}
	wg.Wait()
	var all []Session
	st := map[string]string{}
	for i, j := range jobs {
		if out[i].err != nil {
			st[j.app] = "unavailable: " + out[i].err.Error()
			continue
		}
		st[j.app] = "ok"
		all = append(all, out[i].s...)
	}
	sortSessions(all)
	return all, st
}

func sortSessions(s []Session) {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].App != s[j].App {
			return s[i].App < s[j].App
		}
		if s[i].User != s[j].User {
			return s[i].User < s[j].User
		}
		return s[i].Start < s[j].Start
	})
}

// getJSON fetches and decodes; errors never contain the URL, headers or body (they may hold secrets).
func (m *MediaPoller) getJSON(ctx context.Context, u string, hdr map[string]string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return errors.New("bad request")
	}
	for k, val := range hdr {
		req.Header.Set(k, val)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("timeout")
		}
		return errors.New("unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v); err != nil {
		if ctx.Err() != nil {
			return errors.New("timeout")
		}
		return errors.New("bad response")
	}
	return nil
}

func (m *MediaPoller) jellyfin(ctx context.Context, now time.Time) ([]Session, error) {
	var list []struct {
		Id, UserName, Client, DeviceName string
		NowPlayingItem                   *struct {
			Id, Name, SeriesName           string
			ParentIndexNumber, IndexNumber *int
			MediaSources                   []struct{ Bitrate int64 }
		}
		PlayState struct {
			PlayMethod string
			IsPaused   bool
		}
		TranscodingInfo *struct{ Bitrate int64 }
	}
	err := m.getJSON(ctx, strings.TrimRight(m.cfg.JellyfinURL, "/")+"/Sessions?activeWithinSeconds=30",
		map[string]string{"Authorization": fmt.Sprintf("MediaBrowser Token=%q", m.cfg.JellyfinKey)}, &list)
	if err != nil {
		m.seen, m.keys = map[string]seenEntry{}, nil
		return nil, err
	}
	next := map[string]seenEntry{}
	keys := map[string]string{}
	var out []Session
	for _, s := range list {
		it := s.NowPlayingItem
		if it == nil {
			continue
		}
		e, ok := m.seen[s.Id]
		if !ok || e.item != it.Id {
			e = seenEntry{it.Id, now.Unix()}
		}
		next[s.Id] = e
		title := it.Name
		if it.SeriesName != "" {
			title = it.SeriesName + " " + it.Name
		}
		if it.SeriesName != "" && it.ParentIndexNumber != nil && it.IndexNumber != nil {
			title = fmt.Sprintf("%s S%02dE%02d %s", it.SeriesName, *it.ParentIndexNumber, *it.IndexNumber, it.Name)
		}
		method := s.PlayState.PlayMethod
		if s.PlayState.IsPaused {
			if method == "" {
				method = "paused"
			} else {
				method += " (paused)"
			}
		}
		var bitrate int64
		if s.TranscodingInfo != nil {
			bitrate = s.TranscodingInfo.Bitrate
		} else if len(it.MediaSources) > 0 {
			bitrate = it.MediaSources[0].Bitrate
		}
		ss := Session{App: "jellyfin", User: s.UserName, Title: title,
			Client: s.Client + " on " + s.DeviceName, Method: method, Start: e.start, Bitrate: bitrate}
		if m.CountOnly {
			k, ok := m.keys[s.Id]
			if !ok {
				m.keyN++
				k = "s" + strconv.Itoa(m.keyN)
			}
			keys[s.Id] = k
			ss.User, ss.Title, ss.Client, ss.Key = "", "", "", k
		}
		out = append(out, ss)
	}
	m.seen, m.keys = next, keys // forgets sessions no longer playing
	return out, nil
}

func (m *MediaPoller) subsonic(ctx context.Context, now time.Time, app, base, user, pass string) ([]Session, error) {
	var b [6]byte
	rand.Read(b[:])
	salt := hex.EncodeToString(b[:])
	sum := md5.Sum([]byte(pass + salt))
	q := url.Values{"u": {user}, "s": {salt}, "t": {hex.EncodeToString(sum[:])}, "v": {"1.16.1"}, "c": {"daybook"}, "f": {"json"}}
	var r struct {
		R struct {
			Status string
			Error  struct{ Message string }
			Now    struct {
				Entry []struct {
					Username, Title, Artist, PlayerName string
					MinutesAgo                          int
				}
			} `json:"nowPlaying"`
		} `json:"subsonic-response"`
	}
	if err := m.getJSON(ctx, strings.TrimRight(base, "/")+"/rest/getNowPlaying.view?"+q.Encode(), nil, &r); err != nil {
		return nil, err
	}
	if r.R.Status != "ok" {
		if r.R.Error.Message != "" {
			return nil, errors.New(cleanMsg(r.R.Error.Message, user, pass, salt, q.Get("t")))
		}
		return nil, errors.New("status " + r.R.Status)
	}
	var out []Session
	for _, e := range r.R.Now.Entry {
		title := e.Title
		if e.Artist != "" {
			title = e.Artist + " – " + e.Title
		}
		out = append(out, Session{App: app, User: e.Username, Title: title, Client: e.PlayerName,
			Start: now.Unix() - int64(e.MinutesAgo)*60})
	}
	return out, nil
}

var absMethods = [...]string{"DirectPlay", "DirectStream", "Transcode", "Local"}

// abs parses GET /api/users/online. Field names are verified against the live API; adjust here only.
func (m *MediaPoller) abs(ctx context.Context) ([]Session, error) {
	var r struct {
		UsersOnline  []struct{ Id, Username string }
		OpenSessions []struct {
			UserId, DisplayTitle, DisplayAuthor, MediaPlayer string
			PlayMethod                                       int
			StartedAt                                        int64
		}
	}
	err := m.getJSON(ctx, strings.TrimRight(m.cfg.ABSURL, "/")+"/api/users/online",
		map[string]string{"Authorization": "Bearer " + m.cfg.ABSToken}, &r)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, u := range r.UsersOnline {
		names[u.Id] = u.Username
	}
	var out []Session
	for _, s := range r.OpenSessions {
		user := names[s.UserId]
		if user == "" {
			user = m.absUserName(ctx, s.UserId)
		}
		title := s.DisplayTitle
		if s.DisplayAuthor != "" {
			title = s.DisplayAuthor + " – " + s.DisplayTitle
		}
		method := ""
		if s.PlayMethod >= 0 && s.PlayMethod < len(absMethods) {
			method = absMethods[s.PlayMethod]
		}
		out = append(out, Session{App: "audiobookshelf", User: user, Title: title, Client: s.MediaPlayer,
			Method: method, Start: s.StartedAt / 1000})
	}
	return out, nil
}

// absUserName resolves an ABS user id via the cached /api/users list, refreshed at most every 10 min on a miss.
// A failed lookup is not an error: the session keeps the id.
func (m *MediaPoller) absUserName(ctx context.Context, id string) string {
	if n, ok := m.absNames[id]; ok {
		return n
	}
	if time.Since(m.absNamesAt) < 10*time.Minute {
		return id
	}
	m.absNamesAt = time.Now()
	var r struct{ Users []struct{ Id, Username string } }
	if err := m.getJSON(ctx, strings.TrimRight(m.cfg.ABSURL, "/")+"/api/users",
		map[string]string{"Authorization": "Bearer " + m.cfg.ABSToken}, &r); err != nil {
		return id
	}
	m.absNames = map[string]string{}
	for _, u := range r.Users {
		m.absNames[u.Id] = u.Username
	}
	if n, ok := m.absNames[id]; ok {
		return n
	}
	return id
}

// cleanMsg makes a server-supplied message safe for a status string: secrets masked, control chars dropped, max 100 runes.
func cleanMsg(msg string, secrets ...string) string {
	// longest first: a short secret must not rewrite part of a longer one before it is matched
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, x := range secrets {
		if x != "" {
			msg = strings.ReplaceAll(msg, x, "***")
		}
	}
	msg = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, msg)
	if r := []rune(msg); len(r) > 100 {
		msg = string(r[:100])
	}
	return msg
}

package sample

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const jfFixture = `[
 {"Id":"s1","UserName":"anna","Client":"Jellyfin Web","DeviceName":"Firefox","PlayState":{"IsPaused":false}},
 {"Id":"s2","UserName":"bob","Client":"Android TV","DeviceName":"Shield",
  "NowPlayingItem":{"Id":"i1","Name":"Pilot","SeriesName":"Some Show","ParentIndexNumber":1,"IndexNumber":4},
  "PlayState":{"PlayMethod":"Transcode","IsPaused":true}},
 {"Id":"s3","UserName":"cy","Client":"Web","DeviceName":"Edge",
  "NowPlayingItem":{"Id":"i9","Name":"Film A"},"PlayState":{"PlayMethod":"DirectPlay"}}]`

func newPoller(c MediaConfig) *MediaPoller {
	p := NewMediaPoller(c, nil)
	p.timeout = 300 * time.Millisecond
	return p
}

func TestJellyfinNowPlayingOnly(t *testing.T) {
	body := jfFixture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Sessions" || r.URL.Query().Get("activeWithinSeconds") != "30" ||
			r.Header.Get("Authorization") != `MediaBrowser Token="K"` {
			http.Error(w, "bad", 400)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	p := newPoller(MediaConfig{JellyfinURL: srv.URL, JellyfinKey: "K"})
	t0 := time.Unix(1000, 0)
	got, st := p.Poll(context.Background(), t0)
	if st["jellyfin"] != "ok" || len(st) != 1 || len(got) != 2 {
		t.Fatalf("st=%v got=%v", st, got)
	}
	want := Session{App: "jellyfin", User: "bob", Title: "Some Show S01E04 Pilot",
		Client: "Android TV on Shield", Method: "Transcode (paused)", Start: 1000}
	if got[0] != want {
		t.Fatalf("got %+v want %+v", got[0], want)
	}
	got, _ = p.Poll(context.Background(), t0.Add(10*time.Second))
	if got[0].Start != 1000 {
		t.Fatalf("start moved: %d", got[0].Start)
	}
	// s2 goes idle, s3 changes item.
	body = `[{"Id":"s2","UserName":"bob","Client":"c","DeviceName":"d"},
	 {"Id":"s3","UserName":"cy","Client":"Web","DeviceName":"Edge","NowPlayingItem":{"Id":"i10","Name":"Some Film"},"PlayState":{"PlayMethod":"DirectPlay"}}]`
	got, _ = p.Poll(context.Background(), t0.Add(20*time.Second))
	if len(got) != 1 || got[0].Title != "Some Film" || got[0].Start != 1020 {
		t.Fatalf("%+v", got)
	}
	if _, ok := p.seen["s2"]; ok || len(p.seen) != 1 {
		t.Fatalf("seen=%v", p.seen)
	}
	body = "not json"
	p.Poll(context.Background(), t0.Add(30*time.Second))
	if len(p.seen) != 0 {
		t.Fatalf("seen not cleared: %v", p.seen)
	}
}

func TestJellyfinTitleAndMethodEdges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"Id":"a","UserName":"u","Client":"c","DeviceName":"d","NowPlayingItem":{"Id":"1","Name":"Pilot","SeriesName":"Show"},"PlayState":{"IsPaused":true}}]`))
	}))
	defer srv.Close()
	got, _ := newPoller(MediaConfig{JellyfinURL: srv.URL}).Poll(context.Background(), time.Now())
	if len(got) != 1 || got[0].Title != "Show Pilot" || got[0].Method != "paused" {
		t.Fatalf("%+v", got)
	}
}

func TestSubsonicMessageSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		msg := "bad s=" + q.Get("s") + " t=" + q.Get("t") + " pw=SECRETPW user=" + q.Get("u") + "\n\x07" + strings.Repeat("x", 300)
		b, _ := json.Marshal(map[string]any{"subsonic-response": map[string]any{"status": "failed", "error": map[string]any{"message": msg}}})
		w.Write(b)
	}))
	defer srv.Close()
	_, st := newPoller(MediaConfig{GonicURL: srv.URL, GonicUser: "alice", GonicPass: "SECRETPW"}).Poll(context.Background(), time.Now())
	m := st["gonic"]
	for _, bad := range []string{"SECRETPW", "alice", "\n", "\x07"} {
		if strings.Contains(m, bad) {
			t.Fatalf("leaked %q in %q", bad, m)
		}
	}
	if !strings.Contains(m, "s=*** t=*** pw=***") || len(m) > len("unavailable: ")+100 {
		t.Fatalf("%q", m)
	}
}

func TestSubsonicNowPlaying(t *testing.T) {
	var gotQ map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotQ = map[string]string{"u": q.Get("u"), "s": q.Get("s"), "t": q.Get("t"), "v": q.Get("v"), "c": q.Get("c"), "f": q.Get("f"), "p": q.Get("p")}
		if r.URL.Path != "/rest/getNowPlaying.view" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"subsonic-response":{"status":"ok","nowPlaying":{"entry":[
		 {"username":"dan","title":"Some Track","artist":"Some Artist","minutesAgo":3,"playerName":"Pocket Player"},
		 {"username":"eve","title":"X","artist":"","minutesAgo":0}]}}}`))
	}))
	defer srv.Close()
	p := newPoller(MediaConfig{NavidromeURL: srv.URL, NavidromeUser: "u1", NavidromePass: "pw"})
	got, st := p.Poll(context.Background(), time.Unix(10000, 0))
	if st["navidrome"] != "ok" || len(st) != 1 || len(got) != 2 {
		t.Fatalf("st=%v got=%v", st, got)
	}
	if got[0] != (Session{App: "navidrome", User: "dan", Title: "Some Artist – Some Track", Client: "Pocket Player", Start: 10000 - 180}) {
		t.Fatalf("%+v", got[0])
	}
	if got[1].Title != "X" || got[1].Client != "" {
		t.Fatalf("%+v", got[1])
	}
	sum := md5.Sum([]byte("pw" + gotQ["s"]))
	if len(gotQ["s"]) != 12 || gotQ["t"] != hex.EncodeToString(sum[:]) || gotQ["u"] != "u1" ||
		gotQ["v"] != "1.16.1" || gotQ["c"] != "daybook" || gotQ["f"] != "json" || gotQ["p"] != "" {
		t.Fatalf("auth params %v", gotQ)
	}
}

func TestSubsonicFailedNoSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"subsonic-response":{"status":"failed","error":{"code":40,"message":"Wrong username or password"}}}`))
	}))
	defer srv.Close()
	p := newPoller(MediaConfig{GonicURL: srv.URL, GonicUser: "alice", GonicPass: "SECRETPW"})
	_, st := p.Poll(context.Background(), time.Now())
	if st["gonic"] != "unavailable: Wrong username or password" {
		t.Fatalf("%v", st)
	}
}

func TestABSOpenSessions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/users/online" || r.Header.Get("Authorization") != "Bearer TOK" {
			http.Error(w, "no", 401)
			return
		}
		w.Write([]byte(`{"usersOnline":[{"id":"u1","username":"fay"}],"openSessions":[
		 {"id":"a","userId":"u1","displayTitle":"Some Book","displayAuthor":"Some Author","mediaPlayer":"web","playMethod":2,"startedAt":1700000000000},
		 {"id":"b","userId":"u2","displayTitle":"Solo","displayAuthor":"","mediaPlayer":"app","playMethod":0,"startedAt":1700000005000}]}`))
	}))
	defer srv.Close()
	got, st := newPoller(MediaConfig{ABSURL: srv.URL, ABSToken: "TOK"}).Poll(context.Background(), time.Now())
	if st["audiobookshelf"] != "ok" || len(got) != 2 {
		t.Fatalf("%v %v", st, got)
	}
	if got[0] != (Session{App: "audiobookshelf", User: "fay", Title: "Some Author – Some Book", Client: "web", Method: "Transcode", Start: 1700000000}) {
		t.Fatalf("%+v", got[0])
	}
	if got[1].User != "u2" || got[1].Title != "Solo" || got[1].Method != "DirectPlay" {
		t.Fatalf("%+v", got[1])
	}
}

func TestABSUserNameFromUserList(t *testing.T) {
	lookups := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/users/online": // u2 has no socket, so it is missing from usersOnline (seen live)
			w.Write([]byte(`{"usersOnline":[],"openSessions":[
			 {"id":"b","userId":"u2","displayTitle":"Solo","playMethod":0,"startedAt":1700000005000},
			 {"id":"c","userId":"u9","displayTitle":"Ghost","playMethod":0,"startedAt":1700000006000}]}`))
		case "/api/users":
			lookups++
			w.Write([]byte(`{"users":[{"id":"u2","username":"gus"}]}`))
		default:
			http.Error(w, "no", 404)
		}
	}))
	defer srv.Close()
	p := newPoller(MediaConfig{ABSURL: srv.URL, ABSToken: "TOK"})
	for i := 0; i < 3; i++ {
		got, st := p.Poll(context.Background(), time.Now())
		if st["audiobookshelf"] != "ok" || len(got) != 2 || got[0].User != "gus" || got[1].User != "u9" {
			t.Fatalf("poll %d: %v %+v", i, st, got)
		}
	}
	if lookups != 1 { // the unknown u9 must not trigger a lookup on every poll
		t.Fatalf("lookups = %d, want 1", lookups)
	}
}

func TestABSUnauthorizedNoSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 401) }))
	defer srv.Close()
	_, st := newPoller(MediaConfig{ABSURL: srv.URL, ABSToken: "SECRETTOK"}).Poll(context.Background(), time.Now())
	if !strings.HasPrefix(st["audiobookshelf"], "unavailable: ") || strings.Contains(st["audiobookshelf"], "SECRETTOK") {
		t.Fatalf("%v", st)
	}
}

func TestAppDownIsUnavailableNotFatal(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) }))
	defer bad.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(jfFixture)) }))
	defer good.Close()
	start := time.Now()
	got, st := newPoller(MediaConfig{JellyfinURL: good.URL, NavidromeURL: bad.URL, GonicURL: slow.URL}).Poll(context.Background(), time.Now())
	if time.Since(start) > 2*time.Second {
		t.Fatal("slow app blocked the poll")
	}
	if st["jellyfin"] != "ok" || !strings.HasPrefix(st["navidrome"], "unavailable: ") ||
		!strings.HasPrefix(st["gonic"], "unavailable: ") || len(st) != 3 || len(got) != 2 {
		t.Fatalf("st=%v got=%v", st, got)
	}
}

func TestMediaSortOrder(t *testing.T) {
	s := []Session{{App: "b", User: "a"}, {App: "a", User: "z", Start: 2}, {App: "a", User: "z", Start: 1}, {App: "a", User: "c"}}
	sortSessions(s)
	if s[0].User != "c" || s[1].Start != 1 || s[2].Start != 2 || s[3].App != "b" {
		t.Fatalf("%v", s)
	}
}

func TestCredentialsFileParsing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "media")
	os.WriteFile(p, []byte("# c\n\nJELLYFIN_URL=http://127.0.0.1:8096\nJELLYFIN_KEY = k=1\nNAVIDROME_USER=n\nBOGUS=x\nABS_TOKEN=t\nGONIC_PASS=g\n"), 0o600)
	c, err := LoadMediaConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	want := MediaConfig{JellyfinURL: "http://127.0.0.1:8096", JellyfinKey: "k=1", NavidromeUser: "n", ABSToken: "t", GonicPass: "g"}
	if c != want {
		t.Fatalf("%+v", c)
	}
	if _, err := LoadMediaConfig(p + ".missing"); err == nil {
		t.Fatal("want error")
	}
}

func TestSubsonicMessageShortSecrets(t *testing.T) {
	var salt, tok string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		salt, tok = q.Get("s"), q.Get("t")
		b, _ := json.Marshal(map[string]any{"subsonic-response": map[string]any{"status": "failed", "error": map[string]any{"message": "s=" + salt + " t=" + tok}}})
		w.Write(b)
	}))
	defer srv.Close()
	_, st := newPoller(MediaConfig{GonicURL: srv.URL, GonicUser: "a", GonicPass: "1"}).Poll(context.Background(), time.Now())
	m := st["gonic"]
	for _, v := range []string{salt, tok} {
		for i := 0; i+6 <= len(v); i++ {
			if strings.Contains(m, v[i:i+6]) {
				t.Fatalf("fragment %q of a secret leaked in %q", v[i:i+6], m)
			}
		}
	}
}

func jfPrivFixture() string {
	return `[
 {"Id":"raw-id-aaa","UserName":"viewer-a","Client":"Synthetic Client","DeviceName":"device-a",
  "NowPlayingItem":{"Id":"i1","Name":"Synthetic Film","MediaSources":[{"Bitrate":8000000}]},
  "PlayState":{"PlayMethod":"DirectPlay"}},
 {"Id":"raw-id-bbb","UserName":"viewer-b","Client":"Synthetic Client","DeviceName":"device-b",
  "NowPlayingItem":{"Id":"i2","Name":"Synthetic Show","MediaSources":[{"Bitrate":8000000}]},
  "TranscodingInfo":{"Bitrate":3000000},"PlayState":{"PlayMethod":"Transcode"}}]`
}

func TestJellyfinCountOnlyStrips(t *testing.T) {
	body := jfPrivFixture()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	defer srv.Close()
	m := NewMediaPoller(MediaConfig{JellyfinURL: srv.URL, JellyfinKey: "SYNTHETIC-KEY-0001"}, nil)
	m.CountOnly = true
	got, _ := m.Poll(context.Background(), time.Unix(1000, 0))
	if len(got) != 2 {
		t.Fatalf("sessions %+v", got)
	}
	for i, s := range got {
		if s.Title != "" || s.User != "" || s.Client != "" || s.App != "jellyfin" || s.Start != 1000 {
			t.Errorf("session %d not stripped: %+v", i, s)
		}
	}
	if got[0].Bitrate != 8000000 || got[1].Bitrate != 3000000 { // item bitrate; transcode bitrate wins
		t.Errorf("bitrates %d %d", got[0].Bitrate, got[1].Bitrate)
	}
	if got[0].Key == got[1].Key || got[0].Key == "" || strings.Contains(got[0].Key+got[1].Key, "raw-id") {
		t.Errorf("keys %q %q", got[0].Key, got[1].Key)
	}
	// session ends: its map entry goes; the other keeps its key; a new session gets a fresh key
	body = `[{"Id":"raw-id-bbb","UserName":"viewer-b","NowPlayingItem":{"Id":"i2","Name":"Synthetic Show"}}]`
	got2, _ := m.Poll(context.Background(), time.Unix(1001, 0))
	if len(m.keys) != 1 || len(got2) != 1 || got2[0].Key != got[1].Key {
		t.Errorf("after end: keys %v sessions %+v", m.keys, got2)
	}
}

func TestJellyfinFullKeepsNamesAndBitrate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, jfPrivFixture()) }))
	defer srv.Close()
	m := NewMediaPoller(MediaConfig{JellyfinURL: srv.URL}, nil)
	got, _ := m.Poll(context.Background(), time.Unix(1000, 0))
	if got[0].User != "viewer-a" || got[0].Title != "Synthetic Film" || got[0].Key != "" || got[0].Bitrate != 8000000 {
		t.Errorf("server-style poll changed: %+v", got[0])
	}
}

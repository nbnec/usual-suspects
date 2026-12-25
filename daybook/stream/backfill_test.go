package stream

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"daybook/sample"
	"daybook/store"
)

// TestScanSeriesMatchesDecode: the series scan gives what a full decode and filterSeries give, for names with JSON
// escapes (Windows paths, quotes, <>&, U+2028) and for top, sessions and events holding braces and the word "series".
func TestScanSeriesMatchesDecode(t *testing.T) {
	a := func(v float64) store.Agg { return store.Agg{Min: v, Max: v * 2, Sum: v * 3.000000001, Count: 3} }
	b := store.Bucket{T: 1_800_000_000, Step: 3600, Series: map[string]store.Agg{
		`net.c:\program files\vendor\x.exe.up`: a(1), `net.c:\program files\vendor\x.exe.down`: a(2), `proc.g/a"b.cpu`: a(3),
		"proc.g/<tag>&.cpu": a(4), "proc.g/line\u2028sep.cpu": a(5), "proc.g/ü.cpu": a(1e-7), "host.cpu.user": a(-0), "gpu.nvidia.util": a(1e21),
	}, Top: map[string][]store.TopEntry{"cpu": {{Name: `x},"series":{"host.fake":{`, Group: "g", Sum: 1}}},
		Sessions: []sample.Session{{App: "jellyfin", Title: `}"series":`}}, Events: []sample.Event{{Kind: "note", Text: "{}"}}}
	raw, _ := json.Marshal(b)
	for _, prefixes := range [][]string{{`net.c:\program`}, {`proc.g/a"`, "proc.g/<", "proc.g/line\u2028"}, {"host.", "gpu.", "proc.g/ü"}, {"none"}} {
		got, ok := scanSeries(raw, prefixes)
		if want := filterSeries(b, prefixes); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: scan %v %+v, want %+v", prefixes, ok, got, want)
		}
	}
	nilSeries, _ := json.Marshal(store.Bucket{T: 5, Step: 60})
	if _, ok := scanSeries(nilSeries, []string{"host."}); ok {
		t.Error("null series scanned")
	}
	if got, err := filterRaw(nilSeries, []string{"host."}); err != nil || got.T != 5 || len(got.Series) != 0 {
		t.Errorf("fallback: %+v %v", got, err)
	}
	if _, err := filterRaw([]byte(`{"t":1,"step":60,"series":{"a":{"min":1`), []string{"a"}); err == nil {
		t.Error("truncated bucket accepted")
	}
}

// TestBackfillLinesUnchanged: the passed-through lines are byte for byte the lines the decoding server sent
// (json.Marshal of a backfill chunk), and a filtered fetch carries exactly filterSeries' buckets.
func TestBackfillLinesUnchanged(t *testing.T) {
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := rand.New(rand.NewPCG(3, 4))
	now := time.Now().Unix()
	end := now - now%60 - 1 // whole minutes, so the request below sees the same buckets as the query
	for i := int64(0); i < 150; i++ {
		st.Append(realFrame(uint64(i+1), end-149*60+i*60, r))
		for deadline := time.Now().Add(5 * time.Second); st.LastSeq() < uint64(i+1); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("store never caught up")
			}
		}
	}
	_, p := start(t, st)
	c := dial(t, p, `{"fromSeq":0,"range":20000,"step":60}`)
	var got [][]byte
	for {
		c.c.SetReadDeadline(time.Now().Add(30 * time.Second))
		if !c.sc.Scan() {
			t.Fatal(c.sc.Err())
		}
		got = append(got, bytes.Clone(c.sc.Bytes()))
		if bytes.HasSuffix(c.sc.Bytes(), []byte(`"more":false}`)) {
			break
		}
	}
	var all []store.Bucket
	if err := st.QueryEach(now-20000, now+60, 60, func(b store.Bucket) bool { all = append(all, b); return true }); err != nil {
		t.Fatal(err)
	}
	var want [][]byte // what the decoding server sent
	chunk := []store.Bucket{}
	send := func(more bool) {
		b, _ := json.Marshal(backfill{Kind: "backfill", Buckets: chunk, More: more})
		want, chunk = append(want, b), []store.Bucket{}
	}
	for _, b := range all {
		if chunk = append(chunk, b); len(chunk) == chunkLen {
			send(true)
		}
	}
	send(false)
	if len(got) != len(want) || len(all) < 140 {
		t.Fatalf("%d lines, want %d (%d buckets)", len(got), len(want), len(all))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("line %d differs (%d vs %d bytes):\n got %.300s\nwant %.300s", i, len(got[i]), len(want[i]), got[i], want[i])
		}
	}

	prefixes := []string{"host.cpu.", "probe.internet_ms"}
	c = dial(t, p, `{"fromSeq":0,"range":20000,"step":60,"series":["host.cpu.","probe.internet_ms"]}`)
	var fetched []store.Bucket
	for {
		m := c.next()
		if m.Kind != "backfill" {
			t.Fatalf("got %+v", m)
		}
		if fetched = append(fetched, m.Buckets...); !m.More {
			break
		}
	}
	if len(fetched) != len(all) {
		t.Fatalf("filtered %d buckets, want %d", len(fetched), len(all))
	}
	for i := range all {
		w := filterSeries(all[i], prefixes)
		if !reflect.DeepEqual(fetched[i], w) || len(w.Series) == 0 {
			t.Fatalf("filtered bucket %d: %+v, want %+v", i, fetched[i], w)
		}
	}
}

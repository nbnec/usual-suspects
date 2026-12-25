package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"daybook/flight"
	"daybook/sample"
	"daybook/store"
)

func TestHealthOfferNeverBlocks(t *testing.T) {
	st, err := store.Open(t.TempDir(), func() uint64 { return 1 << 40 })
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec := flight.New(t.TempDir(), 300, 50, 7)
	defer rec.Close()
	hch := make(chan health, 1) // nobody reads: a stuck writer
	out := newOut(st, rec, func(sample.Frame, []sample.Proc) {}, hch, "", nil)
	const t0 = 1_800_000_000
	done := make(chan struct{})
	go func() {
		for i := range int64(100) {
			f := sample.Frame{Seq: uint64(i + 1), T: t0 + i}
			f.Probes.MountState = "idle"
			f.MediaStatus = map[string]string{"jellyfin": "ok", "gonic": "unavailable: timeout"}
			f.Self.CPU, f.Self.RSS = 0.4, 12<<20
			out(f, nil)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("out blocked on a full health channel")
	}
	if len(hch) != 1 {
		t.Fatalf("%d queued, want 1", len(hch))
	}
	got := <-hch
	want := health{T: t0, Seq: 1, MountState: "idle", Media: map[string]string{"jellyfin": "ok", "gonic": "unavailable: timeout"},
		SelfCPU: 0.4, SelfRSS: 12 << 20}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestHealthEveryTenSeconds(t *testing.T) {
	st, err := store.Open(t.TempDir(), func() uint64 { return 1 << 40 })
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec := flight.New(t.TempDir(), 300, 50, 7)
	defer rec.Close()
	hch := make(chan health, 100)
	out := newOut(st, rec, func(sample.Frame, []sample.Proc) {}, hch, "", nil)
	for i := range int64(25) {
		out(sample.Frame{Seq: uint64(i + 1), T: 1_800_000_000 + i}, nil)
	}
	close(hch)
	var seqs []uint64
	for h := range hch {
		seqs = append(seqs, h.Seq)
	}
	if !reflect.DeepEqual(seqs, []uint64{1, 11, 21}) {
		t.Fatalf("offered seqs %v, want [1 11 21]", seqs)
	}
}

func TestWriteHealthFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "health.json")
	ch := make(chan health, 2)
	ch <- health{T: 1, Seq: 1}
	ch <- health{T: 11, Seq: 11, StoreDropped: 3, Paused: true, MountState: "ok", Media: map[string]string{"navidrome": "ok"},
		SelfCPU: 0.5, SelfRSS: 7}
	close(ch)
	writeHealth(path, ch)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"t": 11.0, "seq": 11.0, "storeDropped": 3.0, "paused": true, "mountState": "ok",
		"media": map[string]any{"navidrome": "ok"}, "selfCpu": 0.5, "selfRss": 7.0}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("health.json = %s", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("%d entries in the dir, want only health.json (no temp left)", len(ents))
	}
}

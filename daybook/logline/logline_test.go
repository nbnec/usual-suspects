package logline

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

// A writer that waits on the disk holds nobody up: lines queue, the rest are dropped, and the count is printed next.
func TestBlockedWriter(t *testing.T) {
	var got []string
	entered, release := make(chan struct{}, queued+3), make(chan struct{})
	l := newLog(func(s string) {
		entered <- struct{}{}
		<-release
		got = append(got, s)
	})
	l.print("first")
	<-entered // the writer holds the first line and is still blocked during every print below
	want := []string{"first", "daybook: 3 log lines dropped"}
	for i := range queued + 3 {
		l.print(strconv.Itoa(i))
		if i < queued {
			want = append(want, strconv.Itoa(i))
		}
	}
	l.flush(time.Millisecond) // still blocked: gives up
	close(release)
	l.flush(time.Minute)
	if !slices.Equal(got, want) {
		t.Fatalf("written %q\nwant %q", got, want)
	}
}

func TestFlushWithNothingPrinted(t *testing.T) {
	newLog(func(string) { t.Error("wrote a line") }).flush(time.Minute)
}

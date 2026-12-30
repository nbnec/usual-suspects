// Package logline writes log lines from a goroutine of its own: the tick must not wait on a busy disk to print one.
package logline

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const queued = 64 // lines waiting for the writer; past it a line is dropped and counted

type item struct {
	text string
	done chan struct{} // not nil: a flush, closed when everything before it is written
}

type log struct {
	ch      chan item
	write   func(string)
	start   sync.Once
	dropped atomic.Int64
}

func newLog(write func(string)) *log { return &log{ch: make(chan item, queued), write: write} }

var std = newLog(func(s string) { fmt.Fprintln(os.Stderr, s) }) // os.Stderr is read per line: the service points it at daybook.log

// Print queues one line for stderr. It never blocks.
func Print(s string) { std.print(s) }

// Flush waits until the lines queued so far are written, or until timeout.
func Flush(timeout time.Duration) { std.flush(timeout) }

func (l *log) print(s string) {
	l.start.Do(func() { go l.run() })
	select {
	case l.ch <- item{text: s}:
	default:
		l.dropped.Add(1)
	}
}

func (l *log) run() {
	for it := range l.ch {
		if n := l.dropped.Swap(0); n > 0 {
			l.write(fmt.Sprintf("daybook: %d log lines dropped", n))
		}
		if it.done != nil {
			close(it.done)
			continue
		}
		l.write(it.text)
	}
}

func (l *log) flush(timeout time.Duration) {
	l.start.Do(func() { go l.run() })
	end, done := time.After(timeout), make(chan struct{})
	select {
	case l.ch <- item{done: done}:
	case <-end:
		return
	}
	select {
	case <-done:
	case <-end:
	}
}

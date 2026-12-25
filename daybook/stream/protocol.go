// Package stream serves frames over a unix socket and relays them over SSH.
//
// Protocol: newline-delimited JSON. The client's first line is a Request; after it the client may
// send {"kind":"clock","c":<unix ms>} at any time and gets {"kind":"ping","t":<server unix ms>,"rx":c}
// back. With Range > 0 and Step >= 60 the server first sends the backfill as chunks of at most 100 buckets,
// {"kind":"backfill","buckets":[...],"more":true} ... and a last chunk with "more":false (possibly empty); a client
// swaps the buckets in only after that last chunk. With Range > 0 and Step < 60 the history comes as frames instead
// (FromSeq 0: those with T >= now-Range, at most 3600). Then frames from FromSeq+1 without gaps or duplicates,
// {"kind":"lag"} before a catch-up from the store, and {"kind":"error","msg":...}; an error during a backfill
// voids the chunks before it. Frames carry no command lines. With Slim the frames' procs and cgroups carry only the
// Local tab's field set: procs pid, start, comm, group, cpu, rss, io, ioWrite, gpu, gpus, ui (1-based index into the frame's "users" list, omitted when the process has no user); cgroups name, kind, cpu, memAnon, ioRead, ioWrite,
// plus memFile, psi and throttledPct for the non-Windows kinds; zero values are omitted. A slim frame's win has no adapter
// desc, and carries adapters only when t%5==0 and known and zones only when t%60==0: a slim frame with no "adapters",
// "known" or "zones" key means no update this second, and the client keeps its last value. A client's first frames may carry no
// adapters for up to 4 s and no known sizes or zones for up to 59 s; absent means not yet known.
//
// Mid-stream requests, one JSON object per line of at most 1024 bytes, with an id from 1 up that their answer repeats:
// {"kind":"range","id":N,"from":T0,"to":T1}, {"kind":"procs","id":N}, {"kind":"cmdline","id":N,"pid":P,"start":S,"reveal":false}
// and {"kind":"maskrules","id":N} (extra rules come with their name and description, never their pattern, which may be
// a literal secret and would cross the server's stream key). Each ends in one {"kind":"reply","id":N,"op":kind,...}, with "err" on a refusal or a
// failure ("op":"?" when the line was not understood); a line with no readable id is skipped. A range sends its frames
// first, oldest first, as {"kind":"rframe","id":N,"frame":{...}}, encoded as the client's frames are, with live frames
// between them and "n" in the reply counting them. One request runs at a time per client and a second gets "busy" at
// once; range, procs and maskrules run 1 per 2 s, cmdline 10 per rolling 10 s, counted across all clients (a first line's 1-s history counts as a range and waits for its turn). A request never produces "kind":"error",
// and an older collector ignores all of this, so a client needs a timeout. Live frames and pings share the pipe with
// rframes, so on a slow link they can queue behind rframes in flight: the delay is the in-flight buffer over the link
// rate, bounded and lossless.
package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"daybook/mask"
	"daybook/sample"
)

// Request is the client's first line. Range and Step are seconds; Range 0 means no backfill and
// FromSeq 0 means live frames only. Series, when set, keeps only the bucket series whose names start with one of
// these prefixes and drops Top, Sessions, SessionCounts and Events from the buckets. Slim asks for slim frames.
type Request struct {
	FromSeq uint64   `json:"fromSeq"`
	Range   int64    `json:"range"`
	Step    int64    `json:"step"`
	Series  []string `json:"series,omitzero"`
	Slim    bool     `json:"slim,omitzero"`
}

const (
	chunkLen     = 100     // buckets per backfill line, at most
	chunkBytes   = 4 << 20 // and bytes: a Windows minute bucket is ~55 KB, so 100 of them made 5 MiB lines
	maxSeries    = 16
	maxSeriesLen = 64
)

// Msg is a server line of kind frame, ping, lag, reset or error. Backfill lines are written by hand (Server.backfill).
type Msg struct {
	Kind  string        `json:"kind"`
	Frame *sample.Frame `json:"frame,omitzero"`
	T     int64         `json:"t,omitzero"`
	Rx    int64         `json:"rx,omitzero"`
	Msg   string        `json:"msg,omitzero"`
}

// frameMsg is a frame line: "frame", or "rframe" with the id of the range request it belongs to. Frame is frameLine's value.
type frameMsg struct {
	Kind  string `json:"kind"`
	ID    uint32 `json:"id,omitzero"`
	Frame any    `json:"frame"`
}

// request is a mid-stream line other than clock.
type request struct {
	Kind   string `json:"kind"`
	ID     uint32 `json:"id"`
	From   int64  `json:"from"`
	To     int64  `json:"to"`
	PID    int    `json:"pid"`
	Start  uint64 `json:"start"`
	Reveal bool   `json:"reveal"`
}

// Reply ends every request. Kind is always "reply"; Op is the request's kind, "?" when the line was not understood.
type Reply struct {
	Kind           string      `json:"kind"`
	ID             uint32      `json:"id"`
	Op             string      `json:"op"`
	Err            string      `json:"err,omitzero"`
	T              int64       `json:"t,omitzero"`
	N              int         `json:"n,omitzero"`
	Rules          []mask.Rule `json:"rules,omitzero"`
	Procs          []ProcRow   `json:"procs,omitzero"`
	Truncated      bool        `json:"truncated,omitzero"`
	DetailsPartial bool        `json:"detailsPartial,omitzero"` // some rows lack Exe/Desc/Company/Services: the time budget ran out
	Cmdline        string      `json:"cmdline,omitzero"`        // the one place a command line leaves the collector: one reply per request
	ConnsErr       string      `json:"connsErr,omitzero"`       // the TCP table read failed: rows carry no Conns, which is then unknown, not zero
	Masked         bool        `json:"masked,omitzero"`         // Cmdline went through the masking rules: no reveal asked, or reveal refused (see Hooks.Cmdline)
}

var ErrBadRequest = errors.New("bad request")

// parseRequestLine accepts exactly one JSON object with known fields. Which kinds exist is the caller's check.
func parseRequestLine(b []byte) (request, error) {
	var r request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return r, errors.New("trailing data")
	}
	return r, nil
}

// ParseRequest accepts exactly one JSON object with known fields and non-negative values.
func ParseRequest(line []byte) (Request, error) {
	var r Request
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return r, fmt.Errorf("%w: want a JSON object", ErrBadRequest)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return r, fmt.Errorf("%w: trailing data", ErrBadRequest)
	}
	if r.Range < 0 || r.Step < 0 {
		return r, fmt.Errorf("%w: negative range or step", ErrBadRequest)
	}
	if len(r.Series) > maxSeries {
		return r, fmt.Errorf("%w: more than %d series prefixes", ErrBadRequest, maxSeries)
	}
	for _, p := range r.Series {
		if p == "" || len(p) > maxSeriesLen {
			return r, fmt.Errorf("%w: series prefix empty or longer than %d bytes", ErrBadRequest, maxSeriesLen)
		}
	}
	return r, nil
}

// ProcRow is one process in a procs reply. It has no command line on purpose: those leave only through cmdline.
type ProcRow struct {
	PID      int      `json:"pid,omitzero"`
	Start    uint64   `json:"start,omitzero"`
	Comm     string   `json:"comm,omitzero"`
	User     string   `json:"user,omitzero"`
	Group    string   `json:"group,omitzero"`
	CPU      float64  `json:"cpu,omitzero"`
	RSS      uint64   `json:"rss,omitzero"`
	IO       float64  `json:"io,omitzero"`
	IOWrite  float64  `json:"ioWrite,omitzero"`
	GPU      float64  `json:"gpu,omitzero"`
	Exe      string   `json:"exe,omitzero"`
	Desc     string   `json:"desc,omitzero"`
	Company  string   `json:"company,omitzero"`
	Services []string `json:"services,omitzero"`
	Conns    int      `json:"conns,omitzero"` // open TCP connections of the process, not listeners
}

// Hooks are the Windows-only lookups the server calls on the request path. Either may be nil.
type Hooks struct {
	// Cmdline returns the line and whether it went through the masking rules. Reveal is limited to processes of ordinary
	// local and domain accounts (SID S-1-5-21-*) because the collector runs as SYSTEM and would otherwise unmask what the
	// requester cannot open. Every other account, and a process whose token cannot be read, gets the masked line.
	Cmdline func(pid int, start uint64, reveal bool) (line string, masked bool, err error)
	Details func(pid int, start uint64) sample.ProcDetail
	// Conns returns open TCP connections per PID. procsOp calls it once per reply, not per row; an error leaves Conns off.
	Conns func() (map[int]int, error)
}

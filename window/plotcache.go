package main

import (
	"encoding/binary"
	"hash/maphash"
	"image"
	"image/color"
	"math"

	"gioui.org/op"

	"usualsuspects/ui/chart"
)

// plotPart is one part of a chart's plot (its fills, or its lines) recorded into its own op list and replayed while
// everything drawn into it is unchanged. Gio keys its prepared paths by op list, position and version, so a replayed
// part skips flattening, stroking and the path upload; a part recorded into the frame's ops would be new every frame.
type plotPart struct {
	ops  op.Ops
	call op.CallOp
	sum  uint64
	ok   bool
	recs int // times recorded (tests)
}

// plotBatch collects a part's draws with their inputs: the inputs' hash is the cache key, so whatever changes what is
// drawn (data, size, scale, colours, highlight) records the part again, and nothing else can.
type plotBatch struct {
	h     maphash.Hash
	draws []func(ops *op.Ops)
	buf   [8]byte
}

var plotSeed = maphash.MakeSeed()

func newPlotBatch() *plotBatch {
	b := &plotBatch{}
	b.h.SetSeed(plotSeed)
	return b
}

func (b *plotBatch) u32(v uint32) {
	binary.LittleEndian.PutUint32(b.buf[:4], v)
	b.h.Write(b.buf[:4])
}

func (b *plotBatch) f32s(vs []float32) {
	b.u32(uint32(len(vs)))
	for _, v := range vs {
		b.u32(math.Float32bits(v))
	}
}

func (b *plotBatch) col(c color.NRGBA) {
	b.u32(uint32(c.R)<<24 | uint32(c.G)<<16 | uint32(c.B)<<8 | uint32(c.A))
}

// rect is chart.FillRect.
func (b *plotBatch) rect(r image.Rectangle, c color.NRGBA) {
	b.u32('r')
	for _, v := range []int{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} {
		b.u32(uint32(v))
	}
	b.col(c)
	b.draws = append(b.draws, func(ops *op.Ops) { chart.FillRect(ops, r, c) })
}

// line is polyline (smooth) or chart.PolylineStraight. The slices are kept until flush: the caller must not change them.
func (b *plotBatch) line(xs, ys []float32, c color.NRGBA, width, gap float32, straight bool) {
	b.u32('l')
	if straight {
		b.u32('s')
	}
	b.f32s(xs)
	b.f32s(ys)
	b.col(c)
	b.f32s([]float32{width, gap})
	b.draws = append(b.draws, func(ops *op.Ops) {
		if straight {
			chart.PolylineStraight(ops, xs, ys, 0, c, color.NRGBA{}, width, gap)
			return
		}
		polyline(ops, xs, ys, 0, c, color.NRGBA{}, width, gap)
	})
}

// band is chart.FillBetween. The slices are kept until flush: the caller must not change them.
func (b *plotBatch) band(xs, lo, hi []float32, c color.NRGBA, gap float32) {
	b.u32('b')
	b.f32s(xs)
	b.f32s(lo)
	b.f32s(hi)
	b.col(c)
	b.f32s([]float32{gap})
	b.draws = append(b.draws, func(ops *op.Ops) { chart.FillBetween(ops, xs, lo, hi, c, gap) })
}

// flush draws b into the frame: the recorded part when b hashes the same as last time, else b recorded afresh.
func (p *plotPart) flush(ops *op.Ops, b *plotBatch) {
	if sum := b.h.Sum64(); !p.ok || sum != p.sum {
		p.ops.Reset()
		m := op.Record(&p.ops)
		for _, d := range b.draws {
			d(&p.ops)
		}
		p.call, p.sum, p.ok = m.Stop(), sum, true
		p.recs++
	}
	p.call.Add(ops)
}

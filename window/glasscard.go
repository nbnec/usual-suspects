package main

import (
	"image"
	"image/color"
	"math"

	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// A card is an opaque or translucent ground on glass (a plot, a table in panels and whole), rounded, and with soft
// edges on fading out over a few pixels outside its outline. Its rounded outlines are paths, which Gio prepares on
// the CPU each time they are recorded, so each card shape is recorded once into its own op list and replayed while
// its size, radius, fade and colour hold (Gio's path cache keys on op list, position and version).
type cardKey struct {
	size  image.Point
	rr, w int // corner radius and fade width, px
	col   color.NRGBA
}

type cardRec struct {
	ops  op.Ops
	call op.CallOp
}

// cardCache keeps the shapes drawn this frame and last frame; sweep at the top of each frame drops the older ones.
type cardCache struct {
	cur, old map[cardKey]*cardRec
	recs     int // shapes recorded (tests)
}

func (c *cardCache) sweep() {
	clear(c.old)
	c.old, c.cur = c.cur, c.old
}

// draw paints k's shape with its card's top-left corner at at.
func (c *cardCache) draw(ops *op.Ops, at image.Point, k cardKey) {
	if c.cur == nil {
		c.cur, c.old = map[cardKey]*cardRec{}, map[cardKey]*cardRec{}
	}
	r := c.cur[k]
	if r == nil {
		if r = c.old[k]; r == nil {
			r = &cardRec{}
			m := op.Record(&r.ops)
			cardShape(&r.ops, k)
			r.call = m.Stop()
			c.recs++
		}
		c.cur[k] = r
	}
	defer op.Offset(at).Push(ops).Pop()
	r.call.Add(ops)
}

// cardShape paints k at the origin: the fade as one ring per pixel (no bands at any scale), each a rounded rectangle
// k px outside the card whose alpha makes the composite fall evenly from col.A at the outline to 0 at w, then the card,
// whose composite over the rings is exactly col.A. The rings follow the rounded outline (radius rr + k).
func cardShape(ops *op.Ops, k cardKey) {
	full := float64(k.col.A) / 255
	r := image.Rectangle{Max: k.size}
	fill := func(in, rr int, a float64) {
		c := k.col
		c.A = uint8(math.Round(a * 255))
		paint.FillShape(ops, c, clip.UniformRRect(r.Inset(-in), rr).Op(ops))
	}
	prev := 0.0 // the composite alpha so far
	for i := k.w; i >= 1; i-- {
		t := full * (1 - (float64(i)-0.5)/float64(k.w))
		fill(i, k.rr+i, 1-(1-t)/(1-prev))
		prev = t
	}
	fill(0, k.rr, 1-(1-full)/(1-prev))
}

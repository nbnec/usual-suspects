package main

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func TestParseCrop(t *testing.T) {
	size := image.Pt(1920, 1048)
	if r, err := parseCrop("10, 20,300,400", size); err != nil || r != image.Rect(10, 20, 300, 400) {
		t.Fatalf("got %v %v", r, err)
	}
	if r, err := parseCrop("", size); err != nil || r != image.Rect(0, 0, 1920, 1048) {
		t.Fatalf("empty: %v %v", r, err)
	}
	for _, bad := range []string{"1,2,3", "a,b,c,d", "5,5,5,9", "9,5,3,9", "-1,0,10,10", "0,0,1921,10", "0,0,10,1049"} {
		if _, err := parseCrop(bad, size); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestShotName(t *testing.T) {
	if got := shotName("a/out.png", 0, 1); got != "a/out.png" {
		t.Error(got)
	}
	if got := shotName("a/out.png", 2, 6); got != "a/out-03.png" {
		t.Error(got)
	}
}

func TestDiffShare(t *testing.T) {
	r := image.Rect(0, 0, 100, 10)
	a, b := image.NewRGBA(r), image.NewRGBA(r)
	for y := 0; y < 10; y++ {
		b.SetRGBA(5, y, color.RGBA{255, 0, 0, 255})
	}
	if got := diffShare(a, b, r); math.Abs(got-1) > 1e-9 {
		t.Errorf("1 of 100 columns: %v", got)
	}
	c := image.NewRGBA(r)
	for y := 0; y < 10; y++ {
		c.SetRGBA(99, y, color.RGBA{255, 0, 0, 255}) // inside the excluded right strip
	}
	if got := diffShare(a, c, r); got != 0 {
		t.Errorf("right strip: %v", got)
	}
}

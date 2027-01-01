package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"testing"
)

// Generate instrument inputs locally so the detector is exercised in ordinary
// CI without a browser, the public site, or a checked-in screenshot.
func dashboard(t *testing.T, trackX int, turn float64, arrow bool) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	paint := func(r image.Rectangle, c color.RGBA) { draw.Draw(m, r, image.NewUniform(c), image.Point{}, draw.Src) }
	white := color.RGBA{249, 247, 239, 255}
	paint(m.Bounds(), color.RGBA{42, 63, 72, 255})
	if trackX > 0 {
		paint(image.Rect(trackX-1, 610, trackX+2, 700), white)
	}
	if arrow {
		// Draw a rotated, outlined pointer with the tip facing up at zero.
		sin, cos := math.Sincos(turn)
		for y := 640; y <= 666; y++ {
			for x := 75; x <= 101; x++ {
				u, v := float64(x-88), float64(y-653)
				a, b := math.Abs(u*cos+v*sin), -u*sin+v*cos
				width := (b + 10) * .44
				if a > width || b > 5+.38*a {
					continue
				}
				c := white
				if a < width-1.75 && b < 3+.38*a {
					c = color.RGBA{252, 113, 8, 255}
				}
				m.SetRGBA(x, y, c)
			}
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 82}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestGuidanceFromJPEG(t *testing.T) {
	for _, tc := range []struct {
		x     int
		angle float64
	}{
		{82, -.35}, {88, 0}, {92, .25},
	} {
		dx, angle, err := guidance(dashboard(t, tc.x, tc.angle, true))
		if err != nil || math.Abs(dx-float64(tc.x-88)) > .7 || math.Abs(angle-tc.angle) > .12 {
			t.Errorf("track %d, heading %.2f: offset %.2f heading %.2f, err %v", tc.x, tc.angle, dx, angle, err)
		}
	}
	for _, frame := range [][]byte{nil, dashboard(t, 0, 0, true), dashboard(t, 88, 0, false)} {
		if _, _, err := guidance(frame); err == nil {
			t.Fatal("accepted an unreadable dashboard")
		}
	}
}

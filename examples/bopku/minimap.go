package main

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"slices"
)

// The example uses a fixed 1280x800 viewport. The dashboard compass has a
// centered orange arrow and a white trail. Estimate the trail about one
// car-length above the arrow tip. All measurements come from Chrome's JPEG.
const (
	markerX = 88.1
	markerY = 652.8
)

func colorAt(m image.Image, x, y int) (float64, float64, float64) {
	r, g, b, _ := m.At(x, y).RGBA()
	return float64(r >> 8), float64(g >> 8), float64(b >> 8)
}
func road(m image.Image) (float64, bool) {
	var xs []float64
	for y := 638; y <= 643; y++ {
		var sum, weight float64
		for x := 60; x <= 116; x++ {
			r, g, b := colorAt(m, x, y)
			v := min(r, g, b+12) - 174
			if v > 0 {
				sum += float64(x) * v
				weight += v
			}
		}
		if weight > 60 && weight < 330 {
			xs = append(xs, sum/weight)
		}
	}
	if len(xs) < 4 {
		return 0, false
	}
	slices.Sort(xs)
	if xs[len(xs)-2]-xs[1] > 6 {
		return 0, false
	}
	return (xs[len(xs)/2]+xs[(len(xs)-1)/2])/2 - markerX, true
}

// Compare the bright border and orange interior at subpixel orientations.
// White alone is ambiguous because the road also goes through the marker.
func heading(m image.Image) (float64, bool) {
	type sample struct{ x, y, bright, orange float64 }
	var points []sample
	for y := 642; y <= 664; y++ {
		for x := 77; x <= 99; x++ {
			r, g, b := colorAt(m, x, y)
			points = append(points, sample{float64(x) - markerX, float64(y) - markerY, min(r, g, b), r - b})
		}
	}
	best, angle := math.Inf(-1), 0.0
	for i := -32; i <= 32; i++ {
		a := float64(i) * .025
		sin, cos := math.Sincos(a)
		var score float64
		for _, p := range points {
			x, y := math.Abs(p.x*cos+p.y*sin), -p.x*sin+p.y*cos
			edge := min((y+9)*7/16-x, (4+3*x/7)-y)
			if edge >= .85 {
				score += p.orange - 90
			} else if edge >= -.8 {
				score += p.bright - 145
			} else if edge >= -1.6 {
				score -= max(0, p.bright-160) * .45
			}
		}
		if score > best {
			best, angle = score, a
		}
	}
	return angle, best > 2700
}

func guidance(data []byte) (offset, angle float64, err error) {
	m, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	if m.Bounds().Dx() != 1280 || m.Bounds().Dy() != 800 {
		return 0, 0, errors.New("unexpected viewport for trail map")
	}
	offset, track := road(m)
	angle, marker := heading(m)
	if !track || !marker {
		return 0, 0, errors.New("trail or vehicle not visible on map")
	}
	return offset, angle, nil
}

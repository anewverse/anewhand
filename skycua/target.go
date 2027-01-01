package skycua

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"image"
	"image/draw"
	"math"
	"strings"
)

var (
	ErrNotFound  = errors.New("skycua: no matching visible target")
	ErrAmbiguous = errors.New("skycua: multiple or insufficiently specific targets")
)

// Target is an offline visual locator. Specify one exact accessible label,
// RGB hex color, or tightly cropped same-scale PNG/JPEG template. Labels use
// the in-process View. Pixel matching also works on raw RGB frames.
type Target struct {
	Label    string
	Color    string
	Template []byte
	// Tolerance is a per-channel difference from 1 to 96. Zero uses
	// defaults for JPEG noise. MinPixels is the smallest color region.
	Tolerance, MinPixels int
	Region               image.Rectangle
}

func (t Target) Validate() error {
	n := 0
	if t.Label != "" {
		n++
	}
	if t.Color != "" {
		n++
		if _, err := parseColor(t.Color); err != nil {
			return err
		}
	}
	if len(t.Template) > 0 {
		n++
		img, err := Encoded(t.Template)
		if err != nil {
			return err
		}
		if img.Width < 3 || img.Height < 3 || img.Width > 512 || img.Height > 512 {
			return errors.New("skycua: expected a 3..512 pixel template on each axis")
		}
	}
	if n != 1 || t.Tolerance < 0 || t.Tolerance > 96 || t.MinPixels < 0 || t.MinPixels > MaxPixels || t.Region != (image.Rectangle{}) && t.Region.Empty() {
		return errors.New("skycua: provide one label, RGB color or template and valid matching limits")
	}
	return nil
}

func parseColor(rgb string) ([3]byte, error) {
	data, err := hex.DecodeString(strings.TrimPrefix(rgb, "#"))
	if err != nil || len(data) != 3 {
		return [3]byte{}, errors.New("skycua: expected RRGGBB color")
	}
	return [3]byte(data), nil
}

func rgba(f Image) (*image.RGBA, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	rect := image.Rect(0, 0, f.Width, f.Height)
	if f.Encoding == "rgb" {
		dst := image.NewRGBA(rect)
		stride := max(f.Stride, f.Width*3)
		for y := range f.Height {
			row := f.Data[y*stride:]
			out := dst.Pix[y*dst.Stride:]
			for x := range f.Width {
				out[4*x], out[4*x+1], out[4*x+2], out[4*x+3] = row[3*x], row[3*x+1], row[3*x+2], 255
			}
		}
		return dst, nil
	}
	src, _, err := image.Decode(bytes.NewReader(f.Data))
	if err != nil {
		return nil, err
	}
	if img, ok := src.(*image.RGBA); ok && img.Rect == rect {
		return img, nil
	}
	dst := image.NewRGBA(rect)
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	return dst, nil
}

// Find proposes a single click. It never dispatches input and refuses an
// ambiguous match even if one candidate is larger than the others.
func (t Target) Find(ctx context.Context, q Request) (Action, error) {
	if err := ctx.Err(); err != nil {
		return Action{}, err
	}
	if err := t.Validate(); err != nil {
		return Action{}, err
	}
	frame := q.Observation
	area := image.Rect(0, 0, frame.Width, frame.Height)
	if !t.Region.Empty() {
		area = area.Intersect(t.Region)
	}
	if area.Empty() {
		return Action{}, ErrNotFound
	}
	if t.Label != "" {
		ref := 0
		for _, e := range q.View.Elements {
			if e.Name == t.Label && !e.Disabled && image.Pt(e.X, e.Y).In(area) {
				if ref != 0 {
					return Action{}, ErrAmbiguous
				}
				ref = e.Ref
			}
		}
		if ref == 0 {
			return Action{}, ErrNotFound
		}
		return Action{Kind: "click", Ref: ref}, nil
	}
	m, err := rgba(frame)
	if err != nil {
		return Action{}, err
	}
	var point image.Point
	if t.Color != "" {
		rgb, _ := parseColor(t.Color)
		point, err = t.colorPoint(ctx, m, area, rgb)
	} else {
		pattern, _ := Encoded(t.Template)
		crop, e := rgba(pattern)
		if e != nil {
			return Action{}, e
		}
		point, err = t.templatePoint(ctx, m, area, crop)
	}
	if err != nil {
		return Action{}, err
	}
	return Action{Kind: "click", Point: pixelPoint(point.X, point.Y, q)}, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Flood-fill connected components. For a hollow or concave target, choose
// the matching pixel nearest its centroid, never a point in the empty center.
func (t Target) colorPoint(ctx context.Context, m *image.RGBA, rect image.Rectangle, rgb [3]byte) (image.Point, error) {
	tol, n := t.Tolerance, t.MinPixels
	if tol == 0 {
		tol = 32
	}
	if n == 0 {
		n = 36
	}
	w, h := rect.Dx(), rect.Dy()
	stride := w + 2
	mask := make([]bool, stride*(h+2))
	for y := 0; y < h; y++ {
		if y%64 == 0 && ctx.Err() != nil {
			return image.Point{}, ctx.Err()
		}
		off := m.PixOffset(rect.Min.X, rect.Min.Y+y)
		row := m.Pix[off : off+4*w]
		for x := 0; x < w; x++ {
			p := row[4*x : 4*x+4]
			mask[(y+1)*stride+x+1] = p[3] >= 240 && abs(int(p[0])-int(rgb[0])) <= tol && abs(int(p[1])-int(rgb[1])) <= tol && abs(int(p[2])-int(rgb[2])) <= tol
		}
	}
	found := false
	var hit image.Point
	var queue []int32
	for i, yes := range mask {
		if !yes {
			continue
		}
		mask[i] = false
		queue = append(queue[:0], int32(i))
		var sx, sy int64
		for j := 0; j < len(queue); j++ {
			if j%32768 == 0 && ctx.Err() != nil {
				return image.Point{}, ctx.Err()
			}
			k := int(queue[j])
			sx += int64(k % stride)
			sy += int64(k / stride)
			for _, next := range [...]int{k - 1, k + 1, k - stride, k + stride} {
				if mask[next] {
					mask[next] = false
					queue = append(queue, int32(next))
				}
			}
		}
		if len(queue) < n {
			continue
		}
		if found || len(queue) > w*h*2/3 {
			return image.Point{}, ErrAmbiguous
		}
		cx, cy := float64(sx)/float64(len(queue)), float64(sy)/float64(len(queue))
		best := math.Inf(1)
		for _, k := range queue {
			x, y := int(k)%stride, int(k)/stride
			dx, dy := float64(x)-cx, float64(y)-cy
			if dist := dx*dx + dy*dy; dist < best {
				best = dist
				hit = rect.Min.Add(image.Pt(x-1, y-1))
			}
		}
		found = true
	}
	if !found {
		return image.Point{}, ErrNotFound
	}
	return hit, nil
}

// Compare opaque template pixels at native scale. Reject candidates cheaply
// using contrasting samples before measuring the whole crop. Limit work on
// repetitive patterns instead of returning an arbitrary first hit.
func (t Target) templatePoint(ctx context.Context, m *image.RGBA, rect image.Rectangle, crop *image.RGBA) (image.Point, error) {
	w, h := crop.Rect.Dx(), crop.Rect.Dy()
	if w > rect.Dx() || h > rect.Dy() {
		return image.Point{}, ErrNotFound
	}
	tol := t.Tolerance
	if tol == 0 {
		tol = 15
	}
	type sample struct{ at, r, g, b int }
	var points []sample
	lo, hi := 0, 0
	for y := range h {
		for x := range w {
			p := crop.RGBAAt(x, y)
			if p.A < 240 {
				continue
			}
			points = append(points, sample{y*m.Stride + x*4, int(p.R), int(p.G), int(p.B)})
			luma := func(s sample) int { return s.r + s.g + s.b }
			if luma(points[len(points)-1]) < luma(points[lo]) {
				lo = len(points) - 1
			}
			if luma(points[len(points)-1]) > luma(points[hi]) {
				hi = len(points) - 1
			}
		}
	}
	if len(points) < 9 {
		return image.Point{}, ErrAmbiguous
	}
	anchors := [...]sample{points[lo], points[hi], points[len(points)/2], points[len(points)/4], points[len(points)*3/4]}
	diff := func(offset int, s sample) int {
		p := m.Pix[offset+s.at : offset+s.at+4]
		if p[3] < 240 {
			return 765
		}
		return abs(s.r-int(p[0])) + abs(s.g-int(p[1])) + abs(s.b-int(p[2]))
	}
	budget := 64 << 20
	best := math.MaxInt
	var hit image.Point
	limit := len(points) * tol * 3
	for y := rect.Min.Y; y <= rect.Max.Y-h; y++ {
		if err := ctx.Err(); err != nil {
			return image.Point{}, err
		}
	candidates:
		for x := rect.Min.X; x <= rect.Max.X-w; x++ {
			offset := m.PixOffset(x, y)
			for _, a := range anchors {
				if diff(offset, a) > tol*10 {
					continue candidates
				}
			}
			score := 0
			for _, p := range points {
				budget--
				if budget < 0 {
					return image.Point{}, ErrAmbiguous
				}
				score += diff(offset, p)
				if score > limit {
					continue candidates
				}
			}
			pt := image.Pt(x+w/2, y+h/2)
			if best != math.MaxInt && (abs(pt.X-hit.X) > w/3 || abs(pt.Y-hit.Y) > h/3) {
				return image.Point{}, ErrAmbiguous
			}
			if score < best {
				hit, best = pt, score
			}
		}
	}
	if best == math.MaxInt {
		return image.Point{}, ErrNotFound
	}
	return hit, nil
}

// Locate returns a one-shot policy for single-click tasks. It does not
// repeatedly click a target just because the next frame still contains it.
func (t Target) Locate(ctx context.Context, q Request) (Plan, error) {
	if q.Step > 0 && q.Domain != "grounding" {
		return Plan{Terminal: "finished"}, nil
	}
	a, err := t.Find(ctx, q)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrAmbiguous) {
		kind := "needs_user"
		if q.Domain == "grounding" {
			kind = "grounding_refusal"
		}
		return Plan{Terminal: kind, Message: err.Error()}, nil
	}
	if err != nil {
		return Plan{}, err
	}
	return Plan{Actions: []Action{a}}, nil
}

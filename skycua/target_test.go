package skycua

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/anewverse/anewhand"
)

func picture(t testing.TB, m image.Image, lossy bool) Image {
	t.Helper()
	var b bytes.Buffer
	var err error
	if lossy {
		err = jpeg.Encode(&b, m, &jpeg.Options{Quality: 85})
	} else {
		err = png.Encode(&b, m)
	}
	if err != nil {
		t.Fatal(err)
	}
	frame, err := Encoded(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return frame
}
func targetPage(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(m, m.Bounds(), image.NewUniform(color.RGBA{20, 29, 80, 255}), image.Point{}, draw.Src)
	draw.Draw(m, image.Rect(50, 30, 96, 64), image.NewUniform(color.RGBA{240, 90, 70, 255}), image.Point{}, draw.Src)
	draw.Draw(m, image.Rect(63, 43, 83, 51), image.White, image.Point{}, draw.Src)
	return m
}
func TestTargets(t *testing.T) {
	m := targetPage(220, 108)
	colorTarget := Target{Color: "#f05a46"}
	templateTarget := Target{Template: picture(t, m.SubImage(image.Rect(45, 25, 101, 69)), false).Data}
	for _, lossy := range []bool{false, true} {
		q := NewRequest("button", "grounding", Fast, picture(t, m, lossy))
		for _, target := range []Target{colorTarget, templateTarget} {
			pred, err := Predict(t.Context(), LocalPolicy(target.Locate), q)
			if err != nil || pred.Pixel == nil || !image.Pt(pred.Pixel[0], pred.Pixel[1]).In(image.Rect(50, 30, 96, 64)) {
				t.Fatalf("match lossy=%v at %v %v", lossy, pred, err)
			}
			if target.Color != "" && m.RGBAAt(pred.Pixel[0], pred.Pixel[1]).B != 70 {
				t.Fatal("point in hollow center")
			}
		}
	}
	draw.Draw(m, image.Rect(145, 25, 201, 69), m, image.Pt(45, 25), draw.Src)
	q := NewRequest("button", "grounding", Fast, picture(t, m, false))
	for _, target := range []Target{colorTarget, templateTarget} {
		if _, err := target.Find(t.Context(), q); !errors.Is(err, ErrAmbiguous) {
			t.Fatal(err)
		}
		out, err := Predict(t.Context(), LocalPolicy(target.Locate), q)
		if err != nil || out.Pixel != nil || out.Terminal != "grounding_refusal" {
			t.Fatal(out, err)
		}
		target.Region = image.Rect(125, 0, 215, 105)
		a, err := target.Find(t.Context(), q)
		if err != nil || a.Point == nil || a.Point[0] < .6 {
			t.Fatal(a, err)
		}
	}
	q.Observation = Image{Width: 24, Height: 8, Stride: 76, Data: make([]byte, 76*8), Encoding: "rgb"}
	for y := range 8 {
		for x := 2; x < 10; x++ {
			copy(q.Observation.Data[y*76+3*x:], []byte{240, 90, 70})
		}
	}
	if a, err := colorTarget.Find(t.Context(), q); err != nil || a.Point[0] > .5 {
		t.Fatal(a, err)
	}
	if _, err := (Target{Color: "778899"}).Find(t.Context(), q); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := colorTarget.Find(ctx, q); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestLabelTargetsNeverLeaveHost(t *testing.T) {
	q := request(t)
	q.View = View{Text: "private text", Elements: []anewhand.Element{{Ref: 1, Name: "sensitive", X: 10, Y: 12}}}
	target := Target{Label: "sensitive"}
	a, err := target.Find(t.Context(), q)
	if err != nil || a.Ref != 1 {
		t.Fatal(a, err)
	}
	q.View.Elements = append(q.View.Elements, anewhand.Element{Ref: 2, Name: "sensitive", X: 70, Y: 27})
	if _, err := target.Find(t.Context(), q); !errors.Is(err, ErrAmbiguous) {
		t.Fatal(err)
	}
	for _, jsonWire := range []bool{false, true} {
		b, _, err := encode(q, jsonWire)
		if err != nil || bytes.Contains(b, []byte("private text")) || bytes.Contains(b, []byte("sensitive")) {
			t.Fatal(err, "leaked local view")
		}
	}
}
func BenchmarkColor(b *testing.B) {
	q := NewRequest("target", "grounding", Fast, picture(b, targetPage(1280, 800), true))
	target := Target{Color: "f05a46"}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := target.Find(b.Context(), q); err != nil {
			b.Fatal(err)
		}
	}
}

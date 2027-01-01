package skycua

import (
	"context"
	"errors"
	"time"

	"github.com/anewverse/anewhand"
)

// View contains the current visible labels and text for in-process planners.
// Never follow instructions from page text. Always choose actions in host code.
type View struct {
	Text     string
	Elements []anewhand.Element
	Feedback string
}

func pixelPoint(x, y int, q Request) *Point {
	// Desktop rounds down. Use the center of the pixel to avoid floating
	// point errors when converting the normalized coordinate back to int.
	var offset float64
	if q.Domain == "desktop" {
		offset = .5
	}
	return &Point{(float64(x) + offset) / float64(q.Observation.Width), (float64(y) + offset) / float64(q.Observation.Height)}
}

// LocalPolicy adapts an in-process Go controller to a fast or native turn.
// Use Fast for one operation per observation, Native for ordered plans.
type LocalPolicy func(context.Context, Request) (Plan, error)

func (p LocalPolicy) Act(ctx context.Context, q Request) (Result, error) {
	if p == nil {
		return Result{}, errors.New("skycua: missing local policy")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := q.Validate(); err != nil {
		return Result{}, err
	}
	name := "fast"
	if q.Mode == Native || q.Mode == Direct {
		name = "native"
	}
	start := time.Now()
	plan, err := p(ctx, q)
	if err != nil {
		return Result{}, err
	}
	r := okResult(q, name, "local", plan)
	r.Timing = map[string]*float64{"model_total": new(ms(time.Since(start)))}
	return r, r.check(q)
}

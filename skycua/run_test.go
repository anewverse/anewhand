package skycua

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/anewverse/anewhand"
)

type pageDriver struct {
	anewhand.Held
	actions  []anewhand.Action
	imgs     []Image
	rejectAt int
	releases int
}

func (*pageDriver) Size() (int, int)                  { return 80, 48 }
func (*pageDriver) Close() error                      { return nil }
func (*pageDriver) CheckAction(anewhand.Action) error { return nil }
func (*pageDriver) ExtraActions() []string {
	return strings.Fields("hotkey mouse_down mouse_up key_down key_up copy triple_click middle_click right_click long_press swipe select_option navigate_back navigate_home get_url launch open_app")
}
func (d *pageDriver) Perform(_ context.Context, a anewhand.Action) (anewhand.Frame, error) {
	d.actions = append(d.actions, a)
	if d.rejectAt == len(d.actions) {
		return anewhand.Frame{}, anewhand.ErrUncertain
	}
	if err := d.Update(a); err != nil {
		return anewhand.Frame{}, err
	}
	img := d.imgs[(len(d.actions)-1)%len(d.imgs)]
	return anewhand.Frame{JPEG: img.Data, Elements: []anewhand.Element{{Name: "Save", X: 20, Y: 24}}, Text: "visible", Feedback: a.Action + " receipt"}, nil
}
func (d *pageDriver) ReleaseInputs() (bool, error) {
	if d.Empty() {
		return false, nil
	}
	d.Held = anewhand.Held{}
	d.releases++
	return true, nil
}
func session(t *testing.T) (*anewhand.Session, *pageDriver) {
	t.Helper()
	d := &pageDriver{}
	for i := range 5 {
		d.imgs = append(d.imgs, frameAt(t, i))
	}
	s, err := anewhand.New(d, anewhand.Options{AllowInput: true, ExtendedInput: true, MaxActions: 96})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, d
}
func TestEpisodeHistory(t *testing.T) {
	s, d := session(t)
	var events []Turn
	var id string
	p := PolicyFunc(func(ctx context.Context, q Request) (Result, error) {
		if len(q.History) != q.Step || len(q.Frames) != min(q.Step, 9) || q.View.Text != "visible" {
			t.Fatalf("step %d history %d frames %d", q.Step, len(q.History), len(q.Frames))
		}
		if id == "" {
			id = q.Episode
		}
		if id != q.Episode {
			t.Fatal("changed episode")
		}
		if q.Step == 0 {
			return okResult(q, "native", "uncertainty", Plan{RawText: "internal-only", Actions: []Action{{Kind: "take_note", Text: "private note"}, {Kind: "type", Point: &Point{.5, .5}, Clear: true, Text: "新内容", Enter: true}}}), nil
		}
		if q.Step == 1 {
			if !bytes.Equal(q.Frames[0].Data, d.imgs[0].Data) || q.History[0].NativeResponse != "internal-only" || q.History[0].Feedback != "key receipt" || q.Routing.Escalations != 1 || q.Routing.Sticky != 1 || q.Context["notes"].([]string)[0] != "private note" {
				t.Fatal("unconfirmed or incorrect history")
			}
			return okResult(q, "native", "sticky", Plan{Actions: []Action{{Kind: "click", Ref: 1}}}), nil
		}
		if q.Step == 2 {
			a := q.History[1].Plan.Actions[0]
			if a.Ref != 0 || a.Point == nil || *a.Point != (Point{.25, .5}) || q.Routing.Sticky != 0 {
				t.Fatal(a, q.Routing)
			}
		}
		if q.Step == 12 {
			if len(q.Frames) != 9 || !bytes.Equal(q.Frames[0].Data, d.imgs[8%5].Data) || !bytes.Equal(q.Frames[8].Data, d.imgs[16%5].Data) {
				t.Fatal("misaligned frame window")
			}
			return okResult(q, "native", "verify_finish", Plan{Terminal: "finished", Message: "saved"}), nil
		}
		return okResult(q, "fast", "fast_default", click(.7, .8)), nil
	})
	r, err := Run(t.Context(), s, "test", p, RunOptions{StickySteps: 1, OnTurn: func(turn Turn) { events = append(events, turn) }, Check: func(f anewhand.Frame) bool { return f.Text == "visible" }})
	if err != nil || !r.Verified || r.Answer != "saved" || r.Steps != 13 || r.SlowTurns != 3 || r.Operations != 17 || len(events) != 13 {
		t.Fatal(err, r.Steps, r.SlowTurns, r.Operations)
	}
	if d.actions[2].X != 40 || d.actions[2].Y != 24 || d.actions[3].Key != "Control+a" || d.actions[4].Key != "Backspace" || d.actions[5].Text != "新内容" || d.actions[6].Key != "Enter" || d.actions[7].Ref != 1 {
		t.Fatal(d.actions)
	}
	b, _ := json.Marshal(events)
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "新内容") || strings.Contains(string(b), "internal-only") {
		t.Fatal("leaked trace")
	}
}
func TestExecutionLimitsAndStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plan  Plan
		o     RunOptions
		want  error
		calls int
	}{
		{"steps", click(.5, .5), RunOptions{MaxSteps: 1, Mode: Fast}, ErrSteps, 2},
		{"operations", Plan{Actions: []Action{{Kind: "type", Text: "foo", Clear: true}}}, RunOptions{MaxOperations: 2, Mode: Native}, ErrOperations, 1},
		{"completion", Plan{Terminal: "finished"}, RunOptions{Mode: Fast, Check: func(anewhand.Frame) bool { return false }}, ErrUnverified, 1},
		{"early check", click(.3, .2), RunOptions{Mode: Fast, StopOnCheck: true, Check: func(anewhand.Frame) bool { return true }}, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d := session(t)
			r, err := Run(t.Context(), s, "test", LocalPolicy(func(context.Context, Request) (Plan, error) { return tc.plan, nil }), tc.o)
			if !errors.Is(err, tc.want) || len(d.actions) != tc.calls || r.Verified != (tc.want == nil) {
				t.Fatal(err, len(d.actions), r.Verified)
			}
		})
	}
}
func TestNoReplayOrStaleGoal(t *testing.T) {
	s, d := session(t)
	goals := make(chan string, 1)
	calls := 0
	p := LocalPolicy(func(ctx context.Context, q Request) (Plan, error) {
		calls++
		if q.Task == "obsolete" {
			goals <- "current"
			<-ctx.Done()
			return click(.3, .2), nil
		}
		if q.Task != "current" || len(q.History) != 0 {
			t.Error("old history")
		}
		return Plan{Terminal: "needs_user", Message: "help"}, nil
	})
	r, err := Run(t.Context(), s, "obsolete", p, RunOptions{Goals: goals, Mode: Fast})
	if err != nil || calls != 2 || len(d.actions) != 2 || d.actions[1].Action != "screenshot" || r.Terminal != "needs_user" {
		t.Fatal(err, calls, d.actions)
	}
	d.rejectAt = 5
	p = func(_ context.Context, q Request) (Plan, error) {
		return Plan{Actions: []Action{{Kind: "key_down", Key: "w"}, {Kind: "click", Point: &Point{.5, .5}}, {Kind: "key_up", Key: "w"}}}, nil
	}
	r, err = Run(t.Context(), s, "test", p, RunOptions{Mode: Native})
	if !errors.Is(err, anewhand.ErrUncertain) || r.Operations != 1 || len(d.actions) != 5 || d.releases != 1 || !d.Empty() {
		t.Fatal(err, d.actions, r.Operations)
	}
}
func TestPlanCompilation(t *testing.T) {
	f := anewhand.Frame{FrameID: "0123456789abcdef", Width: 80, Height: 48}
	point := &Point{.5, .25}
	plan := Plan{Actions: []Action{
		{Kind: "hover", Point: point}, {Kind: "mouse_down", Button: "right"}, {Kind: "mouse_up", Button: "right"},
		{Kind: "click", Button: "middle"}, {Kind: "click", Button: "right"}, {Kind: "triple_click"}, {Kind: "long_press"},
		{Kind: "drag", EndPoint: &Point{1, 1}}, {Kind: "swipe", Point: point, EndPoint: &Point{.9, .75}},
		{Kind: "scroll", Direction: "left", Amount: new(2)}, {Kind: "type", Text: "A\r\nB", Enter: true},
		{Kind: "key", Key: "Esc"}, {Kind: "hotkey", Keys: []string{"ctrl", "z"}}, {Kind: "key_down", Keys: []string{"Shift", "w"}}, {Kind: "key_up", Keys: []string{"w", "Shift"}},
		{Kind: "select_option", Index: new(0)}, {Kind: "take_note", Text: "note"}, {Kind: "copy", Text: "clip"}, {Kind: "goto", URL: "https://example.com"},
		{Kind: "open_app", App: "calendar"}, {Kind: "get_url"}, {Kind: "navigate_back"}, {Kind: "navigate_home"}, {Kind: "wait", DurationMS: new(0)}, {Kind: "screenshot", Repeat: 2},
	}}
	c, err := compile(plan, f, "browser", cursor{})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := session(t)
	var names []string
	for _, b := range c.raw {
		var a anewhand.Action
		if err := json.Unmarshal(b, &a); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(s.Actions(), a.Action) {
			t.Fatal(a.Action)
		}
		if a.Action == "scroll" && a.DeltaX != -200 {
			t.Fatal(a)
		}
		if a.Action == "drag" && (a.ToX != 79 || a.ToY != 47) {
			t.Fatal(a)
		}
		names = append(names, a.Action)
	}
	if strings.Join(names, " ") != "move mouse_down mouse_up middle_click right_click triple_click long_press drag swipe scroll type key type key key hotkey key_down key_down key_up key_up select_option screenshot copy launch open_app get_url navigate_back navigate_home screenshot screenshot screenshot" {
		t.Fatal(names)
	}
	for _, bad := range []Action{{Kind: "click"}, {Kind: "key", Key: "alt+foo"}, {Kind: "scroll", Direction: "south"}, {Kind: "drag", Point: point}, {Kind: "right_click", Point: point, Button: "left"}, {Kind: "wait", DurationMS: new(10001)}, {Kind: "select_option"}, {Kind: "type", Text: "a\x00b"}, {Kind: "type", Select: true}, {Kind: "screenshot", Repeat: 129}} {
		if _, err := compile(Plan{Actions: []Action{bad}}, f, "browser", cursor{}); err == nil {
			t.Fatal("invalid operation", bad)
		}
	}
}

func TestGoalDuringNativeSequence(t *testing.T) {
	goals := make(chan string, 1)
	d := &pageDriver{imgs: []Image{frameAt(t, 5)}}
	s, err := anewhand.New(d, anewhand.Options{AllowInput: true, ExtendedInput: true, Authorize: func(_ context.Context, a anewhand.Action) error {
		// The first key was already authorized before the replacement arrived.
		if a.Action == "key_down" {
			goals <- "replacement"
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var turns []Turn
	var id string
	p := LocalPolicy(func(ctx context.Context, q Request) (Plan, error) {
		if q.Task == "old" {
			id = q.Episode
			return Plan{Actions: []Action{{Kind: "key_down", Key: "w"}, {Kind: "click", Point: &Point{.2, .1}}}, Terminal: "finished"}, nil
		}
		if q.Task != "replacement" || q.Episode == id || len(q.History) != 0 || !d.Empty() {
			t.Error("unsafe replacement")
		}
		return Plan{Terminal: "finished", Message: "switched"}, nil
	})
	r, err := Run(t.Context(), s, "old", p, RunOptions{Mode: Native, Goals: goals, OnTurn: func(turn Turn) { turns = append(turns, turn) }})
	if err != nil || r.Answer != "switched" || len(turns) != 2 || !turns[0].Interrupted || turns[0].Operations != 1 || r.Operations != 1 || d.releases != 1 || len(d.actions) != 3 || d.actions[2].Action != "screenshot" {
		t.Fatal(err, turns, r, d.actions)
	}
}

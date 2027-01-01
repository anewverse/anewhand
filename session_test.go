package anewhand

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDriver struct {
	actions []Action
	wait    chan struct{}
	closed  int
	failure error
}

func (*fakeDriver) Size() (int, int) { return 300, 200 }
func (d *fakeDriver) Close() error   { d.closed++; return nil }
func (d *fakeDriver) Perform(ctx context.Context, a Action) (Frame, error) {
	d.actions = append(d.actions, a)
	if d.wait != nil {
		close(d.wait)
		<-ctx.Done()
		return Frame{}, ctx.Err()
	}
	return Frame{JPEG: []byte("private image"), Elements: []Element{{Name: "save", X: 42, Y: 5}, {Disabled: true}}}, d.failure
}

func openTest(t *testing.T, d *fakeDriver, opts Options) *Session {
	t.Helper()
	s, err := New(d, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func shot(t *testing.T, tool *Session) Frame {
	t.Helper()
	v, err := tool.Invoke(t.Context(), []byte(`{"action":"screenshot"}`))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestInputRules(t *testing.T) {
	d := new(fakeDriver)
	ro := openTest(t, d, Options{})
	if strings.Contains(string(ro.Spec().Parameters), "click") {
		t.Fatal("read-only schema advertises input")
	}
	if _, err := ro.Invoke(t.Context(), []byte(`{"action":"click"}`)); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	var seen Action
	tool := openTest(t, d, Options{AllowInput: true, MaxActions: 3, Authorize: func(_ context.Context, a Action) error { seen = a; return nil }})
	if _, err := tool.Invoke(t.Context(), []byte(`{"action":"click","frame":"0000000000000000","ref":1}`)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	f := shot(t, tool)
	f.Elements[0].X = 99
	for _, bad := range []string{
		`"click","ref":1,"x":0,"y":0`, `"click","ref":2`, `"click","ref":3`, `"click","x":null,"y":0`,
		`"click","x":0,"y":0,"y":1`, `"click","x":0`, `"click","x":300,"y":0`, `"click","x":0,"y":-1`,
		`"key","key":"Command+q"`, `"type","text":"\u0000"`, `"type","text":""`, `"screenshot"`,
		`"drag","ref":1,"to_x":0,"to_y":200`, `"scroll","delta_y":0`, `"scroll","delta_y":5000`,
	} {
		raw := fmt.Appendf(nil, `{"frame":"%s","action":%s}`, f.FrameID, bad)
		if _, err := tool.Invoke(t.Context(), raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if len(d.actions) != 1 {
		t.Fatal(d.actions)
	}
	click := fmt.Appendf(nil, `{"action":"click","frame":"%s","ref":1}`, f.FrameID)
	v, err := tool.Invoke(t.Context(), click)
	if err != nil || seen.X != 42 || seen.Y != 5 {
		t.Fatal(seen, err)
	}
	if _, err := tool.Invoke(t.Context(), click); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err := tool.Invoke(t.Context(), fmt.Appendf(nil, `{"action":"move","frame":"%s","x":0,"y":0}`, v.FrameID)); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Invoke(t.Context(), []byte(`{"action":"screenshot"}`)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

func TestFailedActionInvalidatesObservation(t *testing.T) {
	for _, denied := range []bool{true, false} {
		d := new(fakeDriver)
		tool := openTest(t, d, Options{AllowInput: true, Authorize: func(ctx context.Context, a Action) error {
			if denied && a.Action != "screenshot" {
				return errors.New("denied")
			}
			return nil
		}})
		f := shot(t, tool)
		d.failure = errors.New("capture failed")
		raw := fmt.Appendf(nil, `{"action":"key","key":"Tab","frame":"%s"}`, f.FrameID)
		if _, err := tool.Invoke(t.Context(), raw); err == nil {
			t.Fatal("unexpected success")
		}
		if _, err := tool.Invoke(t.Context(), raw); !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
		if denied && len(d.actions) != 1 {
			t.Fatal("denied input dispatched")
		}
	}
}

func TestCloseInterrupts(t *testing.T) {
	d := &fakeDriver{wait: make(chan struct{})}
	s := openTest(t, d, Options{})
	tool := s
	done := make(chan error, 1)
	go func() { _, err := tool.Invoke(t.Context(), []byte(`{"action":"screenshot"}`)); done <- err }()
	select {
	case <-d.wait:
	case <-time.After(time.Second):
		t.Fatal("no driver call")
	}
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() { s.Close() })
	}
	group.Wait()
	if err := <-done; !errors.Is(err, context.Canceled) || d.closed != 1 {
		t.Fatal(err, d.closed)
	}
	if _, err := tool.Invoke(t.Context(), []byte(`{"action":"screenshot"}`)); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestVisionScope(t *testing.T) {
	s := openTest(t, new(fakeDriver), Options{})
	f := shot(t, s)
	data, _ := json.Marshal(f)
	if strings.Contains(string(data), "private image") || strings.Contains(string(data), "cHJpdmF0Z") {
		t.Fatal("image leaked")
	}
}

func TestDesktopRequiresExplicitAuthorization(t *testing.T) {
	if _, err := OpenDesktop("com.example.app", Options{}); !errors.Is(err, ErrAuthorization) {
		t.Fatal(err)
	}
}

func TestOneTokenOneAction(t *testing.T) {
	d := new(fakeDriver)
	s := openTest(t, d, Options{AllowInput: true})
	f := shot(t, s)
	done := make(chan error, 8)
	for range 8 {
		go func() { _, err := s.Click(t.Context(), f, "save"); done <- err }()
	}
	successes := 0
	for range 8 {
		err := <-done
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	if successes != 1 || len(d.actions) != 2 {
		t.Fatal(successes, d.actions)
	}
}

func TestUncertainStopsSession(t *testing.T) {
	d := new(fakeDriver)
	s := openTest(t, d, Options{AllowInput: true})
	f := shot(t, s)
	d.failure = errors.Join(ErrUncertain, context.DeadlineExceeded)
	if _, err := s.Click(t.Context(), f, "save"); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	d.failure = nil
	if _, err := s.Observe(t.Context()); !errors.Is(err, ErrUncertain) || len(d.actions) != 2 {
		t.Fatal(err, d.actions)
	}
}

func TestControlChanges(t *testing.T) {
	a := []Element{{Name: "A", Focused: true, Checked: new(false)}, {Name: "B"}}
	b := []Element{{Name: "A", Focused: true, Checked: new(true)}, {Name: "B"}}
	if SameControl(a, b, 1) || SameFocus(a, b, true) {
		t.Fatal("changed checkbox accepted")
	}
	b[0].Checked = new(false)
	if !SameFocus(a, b, true) {
		t.Fatal("unchanged focus rejected")
	}
	b[0].Focused = false
	b[1].Focused = true
	if SameFocus(a, b, false) || SameFocus(nil, nil, true) {
		t.Fatal("missing or changed focus accepted")
	}
}

func TestDynamicButtonOrdering(t *testing.T) {
	btn := Element{Name: "1", Role: "AXButton", X: 38, Y: 70}
	old := []Element{{Name: "Clear", Role: "AXButton"}, btn}
	if !SameControl(old, []Element{btn}, 2) {
		t.Fatal("unique stationary button moved in tree")
	}
	moved := btn
	moved.Y++
	disabled := btn
	disabled.Disabled = true
	for _, list := range [][]Element{{moved}, {disabled}, {btn, moved}, {{Role: "AXTextField", Name: "1", X: 38, Y: 70}}, nil} {
		if SameControl(old, list, 2) {
			t.Fatal("ambiguous or changed button", list)
		}
	}
}

type indicatorFixture struct {
	fakeDriver
	starts int
}

func (d *indicatorFixture) AnewHandTarget() (int, int, string) {
	d.starts++
	return 999999, 0, "fixture"
}
func TestIndicatorSessionLifetime(t *testing.T) {
	d := new(indicatorFixture)
	allowed := false
	s, err := New(d, Options{Authorize: func(ctx context.Context, a Action) error {
		if !allowed {
			return ErrAuthorization
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Observe(t.Context()); err == nil || d.starts != 0 {
		t.Fatal("indicated denied observation")
	}
	allowed = true
	shot(t, s)
	shot(t, s)
	if d.starts != 1 || s.stopIndicator == nil {
		t.Fatal("indicator lifetime")
	}
	stopped := 0
	end := s.stopIndicator
	s.stopIndicator = func() { end(); stopped++ }
	s.Close()
	s.Close()
	if stopped != 1 || d.closed != 1 {
		t.Fatal("leaked or double-released status")
	}
}

package anewhand

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type heldDriver struct {
	fakeDriver
	Held
	releases int
}

func (*heldDriver) ExtraActions() []string {
	return []string{"mouse_down", "mouse_up", "hotkey", "key_down", "key_up", "long_press", "copy", "launch"}
}
func (*heldDriver) CheckAction(a Action) error {
	if a.Action == "launch" {
		return errors.New("untrusted URL")
	}
	return nil
}
func (d *heldDriver) Perform(ctx context.Context, a Action) (Frame, error) {
	if err := d.Update(a); err != nil {
		return Frame{}, err
	}
	return d.fakeDriver.Perform(ctx, a)
}
func (d *heldDriver) ReleaseInputs() (bool, error) {
	if d.Empty() {
		return false, nil
	}
	d.releases++
	d.Held = Held{}
	return true, nil
}
func heldSession(t *testing.T, o Options) (*heldDriver, *Session) {
	t.Helper()
	d := &heldDriver{}
	s, err := New(d, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return d, s
}
func plan(f Frame, args ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(args))
	for i, op := range args {
		out[i] = json.RawMessage(`{"frame":"` + f.FrameID + `",` + op + `}`)
	}
	return out
}

func TestExtendedSessionBounds(t *testing.T) {
	for _, o := range []Options{{ExtendedInput: true}, {AllowInput: true}} {
		_, s := heldSession(t, o)
		if slices.Contains(s.Actions(), "key_down") || strings.Contains(string(s.Spec().Parameters), "hotkey") {
			t.Fatal("extended input advertised without grant")
		}
		f := shot(t, s)
		if _, err := s.Invoke(t.Context(), plan(f, `"action":"key_down","key":"x"`)[0]); err == nil {
			t.Fatal("key_down accepted")
		}
	}
	d, s := heldSession(t, Options{AllowInput: true, ExtendedInput: true, MaxActions: 4})
	f := shot(t, s)
	const down = `"action":"key_down","key":"ctrl"`
	for _, bad := range []string{`"action":"launch","url":"https://elsewhere.invalid"`, `"action":"long_press","x":0,"y":1,"duration_ms":0`, `"action":"mouse_down","x":300,"y":0`, `"action":"key_down","key":"Control"`, `"action":"key_down","key":"v"`, `"action":"key_up","key":"Shift"`, `"action":"click","ref":1`, `"action":"key_down","key":"Meta+a"`, `"action":"scroll","x":0,"delta_y":1`} {
		if _, err := s.Sequence(t.Context(), f.FrameID, plan(f, down, bad)); err == nil || len(d.actions) != 1 {
			t.Fatalf("bad suffix executed: %q err=%v", bad, err)
		}
	}
	if _, err := s.Sequence(t.Context(), f.FrameID, plan(f, down, down, down, down)); !errors.Is(err, ErrLimit) || len(d.actions) != 1 {
		t.Fatal(err)
	}
	next, err := s.Sequence(t.Context(), f.FrameID, plan(f, down, `"action":"move","x":30,"y":1`, `"action":"key_up","key":"Control"`))
	if err != nil || next.FrameID == "" || next.FrameID == f.FrameID || !d.Empty() || len(d.actions) != 4 {
		t.Fatal(err, d.actions)
	}
	if d.actions[1].Frame != f.FrameID || d.actions[2].Frame == d.actions[1].Frame || d.actions[3].Frame == d.actions[2].Frame {
		t.Fatal("tokens reused")
	}
}
func TestSessionPartialCleanup(t *testing.T) {
	denied := errors.New("not authorized")
	d, s := heldSession(t, Options{AllowInput: true, ExtendedInput: true, Authorize: func(_ context.Context, a Action) error {
		if a.Action == "move" {
			return denied
		}
		return nil
	}})
	f := shot(t, s)
	down := `"action":"mouse_down","x":0,"y":1`
	got, err := s.Sequence(t.Context(), f.FrameID, plan(f, down, `"action":"move","x":2,"y":3`, `"action":"mouse_up","x":2,"y":3`))
	var partial *SequenceError
	if !errors.As(err, &partial) || !errors.Is(err, denied) || partial.Completed != 1 || got.FrameID == "" || len(d.actions) != 2 || !d.Empty() || d.releases != 1 {
		t.Fatal(err, d.actions, d.Held)
	}
	if _, err = s.Invoke(t.Context(), plan(got, down)[0]); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	f = shot(t, s)
	if _, err = s.Invoke(t.Context(), plan(f, down)[0]); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil || d.releases != 2 || d.closed != 1 || !d.Empty() {
		t.Fatal(err)
	}
}
func TestWaitCancellation(t *testing.T) {
	d, s := heldSession(t, Options{AllowInput: true, ExtendedInput: true})
	f := shot(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, err := s.Sequence(ctx, f.FrameID, plan(f, `"action":"key_down","key":"a"`, `"action":"wait","duration_ms":9000`, `"action":"key_up","key":"a"`))
	if !errors.Is(err, context.DeadlineExceeded) || !d.Empty() || len(d.actions) != 2 || d.releases != 1 {
		t.Fatal(err, d.actions)
	}
}
func TestKeyAliases(t *testing.T) {
	for input, want := range map[string]string{"cmd+Shift+KeyA": "Meta+Shift+a", "Ctrl++": "Control++", "return": "Enter", "pgDn": "PageDown", "Alt+Left": "Alt+ArrowLeft", " ": "Space", "Digit4": "4", "f12": "F12"} {
		parts, err := ParseChord(input)
		if err != nil || strings.Join(parts, "+") != want {
			t.Fatal(input, parts, err)
		}
	}
	for _, input := range []string{"", "ctrl+control+v", "a+b", "Alt+", "Ctrl+volume_up", "Control+Shift+F27", "Ctrl+😆"} {
		if _, err := ParseChord(input); err == nil {
			t.Fatal(input)
		}
	}
}

type recyclingCapture struct {
	fakeDriver
	buf [4]byte
}

func (d *recyclingCapture) Perform(_ context.Context, _ Action) (Frame, error) {
	d.buf[0]++
	return Frame{JPEG: d.buf[:]}, nil
}
func TestHistoryOwnsCaptures(t *testing.T) {
	d := &recyclingCapture{}
	s, err := New(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, second := shot(t, s), shot(t, s)
	if first.JPEG[0] != 1 || second.JPEG[0] != 2 {
		t.Fatal("driver reused historical image", first.JPEG, second.JPEG)
	}
}
